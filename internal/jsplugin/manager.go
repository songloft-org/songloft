package jsplugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"songloft/internal/database"
	"songloft/internal/jsruntime"
	"songloft/internal/models"
	"songloft/internal/services"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"
)

// 懒加载 / EnsureLoaded 的语义错误。路由层据此区分 4xx/5xx。
var (
	// ErrPluginDisabled 插件被用户主动禁用（DB status=inactive）
	ErrPluginDisabled = errors.New("jsplugin: plugin disabled")
	// ErrPluginNotFound 插件不存在
	ErrPluginNotFound = errors.New("jsplugin: plugin not found")
	// ErrPluginErrorState 插件处于 error 状态且尚未到自愈窗口
	ErrPluginErrorState = errors.New("jsplugin: plugin in error state")
)

// Manager 是 JS 插件系统的入口和协调器
type Manager struct {
	repo              Repository
	packager          *PackageManager // 用于启动时从本地 zip 文件重建插件记录
	scheduler         *ServiceScheduler
	jsManager         *jsruntime.JSEnvManager
	services          sync.Map // map[string]*JSService (entryPath -> service)
	pluginsDir        string   // data/jsplugins/
	pluginsDataDir    string   // data/jsplugins_data/
	basePath          string   // URL 基础路径，用于反向代理子路径部署
	webCoreFS         fs.FS    // 完整版内嵌的 Lynx Web 运行时，供 WebView 回退使用
	router            chi.Router
	db                database.DB                 // 数据库访问
	authService       *services.AuthService       // 用于生成插件 JWT Token
	songDownloader    *services.SongDownloader    // 歌曲下载服务（bridge songs.download 用）
	songService       *services.SongService       // 歌曲服务（bridge songs.create/update/delete 用）
	playlistService   *services.PlaylistService   // 歌单服务（bridge playlists.* 写操作用）
	songTagService    *services.SongTagService    // 标签服务（bridge tags.* 用）
	metadataRefresher *services.MetadataRefresher // 元数据刷新服务（bridge songs.refreshMetadata 用）
	configService     *services.ConfigService     // 配置服务（keep-alive 白名单等）
	networkSettingsMu sync.Mutex
	cacheService      *services.CacheService // 缓存服务（serveFile seek 流）
	pluginToken       string                 // 插件专用的永久 JWT Token（启动时生成一次）
	port              string                 // 服务器监听端口
	portMu            sync.RWMutex
	healthChecker     *HealthChecker
	hotReloader       *HotReloader
	autoUpdater       *AutoUpdater
	cancelFunc        context.CancelFunc
	mu                sync.RWMutex
	// loadGroup 对懒加载/恢复加载按 entryPath 去重并发，
	// 避免同一插件因高并发请求被并行 LoadPlugin 多次（hash 反复校验、scheduler 重复注册等）。
	loadGroup                singleflight.Group
	publicPathPrefixes       []string // 无需 JWT 的路径前缀（通过 RefreshPublicPaths 从 DB 加载，运行时可刷新）
	playEventSubscribers     sync.Map // 已订阅播放事件的插件 entryPath 集合
	playlistSongsSubscribers sync.Map
	playlistEvents           chan playlistChangeBatch
	playlistEventsCancel     context.CancelFunc
	playlistEventsDone       chan struct{}
	// lyricProviders 记录声明了歌词提供能力的插件 entryPath 集合。
	// 语义是"已知歌词提供者"而非"当前已加载"：插件被空闲驱逐(UnloadPlugin)时**不**从此集合移除，
	// 否则驱逐后 SearchLyrics 遍历到空集合会直接短路，永远无法懒加载唤醒插件(#303)。
	// 仅在插件 JS 主动 unregisterProvider(用户关闭歌词功能)或被禁用(DisablePlugin)时才删除。
	lyricProviders sync.Map
	// coverProviders 记录声明了封面提供能力的插件 entryPath 集合。
	// 语义与 lyricProviders 完全一致：插件被空闲驱逐时不从此集合移除，
	// 仅在插件 JS 主动 unregisterProvider 或被禁用(DisablePlugin)时才删除。
	coverProviders       sync.Map
	mediaPlayerProviders sync.Map
	mediaPlayerMu        sync.RWMutex
	onMediaPlayerChange  func()
}

// NewManager 创建 JS 插件管理器
func NewManager(repo Repository, pluginsDir, pluginsDataDir, basePath string, router chi.Router, db database.DB) *Manager {
	m := &Manager{
		repo:           repo,
		packager:       NewPackageManager(pluginsDir, pluginsDataDir, repo),
		scheduler:      NewServiceScheduler(1),
		jsManager:      jsruntime.NewJSEnvManager(),
		pluginsDir:     pluginsDir,
		pluginsDataDir: pluginsDataDir,
		basePath:       basePath,
		router:         router,
		db:             db,
	}
	m.startPlaylistEvents()
	return m
}

// Packager 返回内部的 PackageManager（供 handlers 复用，避免重复构造）
func (m *Manager) Packager() *PackageManager {
	return m.packager
}

// SetWebCoreFS 注入内嵌的 web-core 根目录，必须在注册路由前调用。
// lite 构建可传 nil，继续使用磁盘上的 web-core 目录。
func (m *Manager) SetWebCoreFS(runtimeFS fs.FS) {
	m.webCoreFS = runtimeFS
}

// DetectPluginIcon 检测插件 static 目录中的图标文件。
// 支持精确匹配和带 content hash 指纹的文件名（如 icon.svg → icon.abc123.svg）。
func (m *Manager) DetectPluginIcon(entryPath string) string {
	return detectIconInDir(filepath.Join(m.pluginsDataDir, entryPath, "static"))
}

// ResolvePluginIcon 将 manifest 中声明的 icon 文件名解析为实际磁盘上的文件名。
// 插件构建工具会给静态文件加 content hash 指纹（icon.svg → icon.abc123.svg），
// 此方法匹配带指纹的真实文件名。若精确匹配或 glob 匹配不到则返回空串。
func (m *Manager) ResolvePluginIcon(entryPath, declaredIcon string) string {
	staticDir := filepath.Join(m.pluginsDataDir, entryPath, "static")
	target := filepath.Join(staticDir, declaredIcon)
	if _, err := os.Stat(target); err == nil {
		return declaredIcon
	}
	ext := filepath.Ext(declaredIcon)
	base := strings.TrimSuffix(declaredIcon, ext)
	pattern := filepath.Join(staticDir, base+".*"+ext)
	matches, err := filepath.Glob(pattern)
	if err == nil && len(matches) > 0 {
		return filepath.Base(matches[0])
	}
	return ""
}

func detectIconInDir(dir string) string {
	for _, ext := range []string{".svg", ".png", ".webp"} {
		pattern := filepath.Join(dir, "icon"+ext)
		if _, err := os.Stat(pattern); err == nil {
			return "icon" + ext
		}
		globPattern := filepath.Join(dir, "icon.*"+ext)
		matches, _ := filepath.Glob(globPattern)
		if len(matches) > 0 {
			return filepath.Base(matches[0])
		}
	}
	return ""
}

// SetAuthService 设置认证服务和端口，并生成插件专用的永久 JWT Token（参考 WASM 插件的做法，启动时只生成一次）
func (m *Manager) SetAuthService(authService *services.AuthService, port string) {
	m.authService = authService
	m.SetPort(port)

	// 生成插件专用的永久 JWT Token
	if authService != nil {
		token, err := authService.GeneratePluginToken(context.Background())
		if err != nil {
			slog.Error("生成 JS 插件 JWT Token 失败", "error", err)
			return
		}
		m.pluginToken = token
		slog.Info("JS 插件 JWT Token 已生成")
	}
}

// SetPort updates the listener port exposed to plugins. Bundle mode starts on
// port 0 and only learns the actual port after net.Listen succeeds. Existing
// bridge handlers are updated as well because they keep the port they were
// created with.
func (m *Manager) SetPort(port string) {
	m.portMu.Lock()
	m.port = port
	m.services.Range(func(_, value any) bool {
		if service, ok := value.(*JSService); ok && service.bridgeHandler != nil {
			service.bridgeHandler.setPort(port)
		}
		return true
	})
	m.portMu.Unlock()
}

// SetSongDownloader 注入歌曲下载服务（bridge songs.download 调用）。
func (m *Manager) SetSongDownloader(d *services.SongDownloader) {
	m.songDownloader = d
}

// SetServices 注入歌曲、歌单和标签服务（bridge songs/playlists/tags 调用）。
func (m *Manager) SetServices(songService *services.SongService, playlistService *services.PlaylistService, songTagService *services.SongTagService) {
	m.songService = songService
	m.playlistService = playlistService
	m.songTagService = songTagService
	if playlistService != nil {
		playlistService.SetOnSongsChange(m.BroadcastPlaylistSongsChange)
	}
}

// SetConfigService 注入配置服务（keep-alive 白名单等）。
func (m *Manager) SetConfigService(cs *services.ConfigService) {
	m.configService = cs
	m.RefreshNetworkRestriction()
}

// RefreshNetworkRestriction applies the persisted shared settings to new plugin connections.
func (m *Manager) RefreshNetworkRestriction() {
	if m == nil || m.configService == nil {
		return
	}
	m.networkSettingsMu.Lock()
	defer m.networkSettingsMu.Unlock()

	enabled := m.configService.IsPluginNetworkRestricted()
	var allowlist []*net.IPNet
	if enabled {
		config, err := m.configService.GetConfig(context.Background(), services.ProxyPrivateAllowlistConfigKey)
		if err == nil {
			var entries []string
			if err = json.Unmarshal([]byte(config.Value), &entries); err == nil {
				allowlist, err = services.ParseAllowlist(entries)
			}
		}
		if err != nil && !errors.Is(err, database.ErrNotFound) {
			slog.Warn("加载插件私网白名单失败，拒绝私网目标", "error", err)
		}
	}
	m.jsManager.PluginNetwork().SetRestriction(enabled, allowlist)
}

// SetCacheService 注入缓存服务（serveFile seek 流）。
func (m *Manager) SetCacheService(cs *services.CacheService) {
	m.cacheService = cs
}

func (m *Manager) SetMetadataRefresher(mr *services.MetadataRefresher) {
	m.metadataRefresher = mr
}

// pluginKeepAliveSetting 是 plugin_keep_alive 配置的 JSON 结构。
type pluginKeepAliveSetting struct {
	Plugins []string `json:"plugins"`
}

// IsPluginKeepAlive 检查指定插件是否在常驻白名单中。
func (m *Manager) IsPluginKeepAlive(entryPath string) bool {
	if m.configService == nil {
		return false
	}
	var cfg pluginKeepAliveSetting
	if err := m.configService.GetJSON("plugin_keep_alive", &cfg); err != nil {
		return false
	}
	return slices.Contains(cfg.Plugins, entryPath)
}

// Start 启动 JS 插件管理器（清理旧数据 → 重建 → 加载插件 → 健康检查 → 热更新监控）
func (m *Manager) Start(ctx context.Context) error {
	// 创建 HealthChecker 和 HotReloader
	m.healthChecker = NewHealthChecker(m)
	m.hotReloader = NewHotReloader(m)
	m.autoUpdater = NewAutoUpdater(m)

	// 创建内部 context
	internalCtx, cancel := context.WithCancel(ctx)
	m.cancelFunc = cancel

	// 从本地 zip 文件同步插件记录：
	//   - 新发现 zip → InstallFromUpload（强制 manifest hash 校验）
	//   - 已有记录但 zipHash 不一致 → Update（重新计算规范化 hash）
	//   - 数据库有但 zip 文件不在 → 删除孤儿记录
	// SyncPluginsFromDirectory 返回完整的插件列表，直接复用，
	// 避免再次调用 repo.GetAll() 引发与 WASM 插件管理器的 SQLITE_BUSY 锁竞争。
	synced, err := m.packager.SyncPluginsFromDirectory()
	if err != nil {
		slog.Error("sync js plugins from directory failed", "error", err)
		// 同步失败不阻断启动
	} else {
		slog.Info("js plugins synced from directory", "count", len(synced))
	}

	// 直接使用 Sync 返回的完整列表加载插件，无需再查 DB
	m.loadPlugins(internalCtx, synced)

	// Sync 可能新增/更新了带 publicPaths 的插件，刷新内存缓存
	m.RefreshPublicPaths()

	// 打印插件的静态页面访问 URL（基于 synced 列表，不依赖插件是否 active）
	m.logPluginStaticURLs(synced)

	// 启动健康检查
	m.healthChecker.Start(internalCtx)

	// 启动热更新文件监控
	go m.hotReloader.WatchForChanges(internalCtx)

	// 启动后台自动更新（开关默认关闭，运行时读取 plugin_auto_update 配置）
	go m.autoUpdater.Run(internalCtx)

	return nil
}

// LoadAll 加载所有 active 状态的插件（从 DB 读取，用于热重载等场景）
func (m *Manager) LoadAll(ctx context.Context) error {
	plugins, err := m.repo.GetAll(ctx)
	if err != nil {
		return fmt.Errorf("get all js plugins: %w", err)
	}

	m.loadPlugins(ctx, plugins)
	return nil
}

// loadPlugins 加载给定列表中所有 active 状态的插件（内部方法，避免重复查 DB）
func (m *Manager) loadPlugins(ctx context.Context, plugins []*JSPlugin) {
	for _, plugin := range plugins {
		if plugin.Status != JSPluginStatusActive {
			continue
		}
		// 插件管理器是异步启动的（app.Init 里 go Start），而 HTTP 路由早已就绪：
		// 走到这里之前插件可能已被请求/音源触发的 EnsureLoaded 懒加载出来了。
		// LoadPlugin 现在对此幂等，这里再显式跳过一次，省掉无谓的 singleflight 往返。
		if _, ok := m.GetService(plugin.EntryPath); ok {
			slog.Info("js plugin already loaded on demand, skip startup load", "entryPath", plugin.EntryPath)
			continue
		}
		if err := m.LoadPlugin(ctx, plugin); err != nil {
			slog.Error("failed to load js plugin", "entryPath", plugin.EntryPath, "error", err)
			// 标记为错误状态
			_ = m.repo.UpdateStatus(ctx, plugin.ID, JSPluginStatusError)
			continue
		}
		slog.Info("js plugin loaded", "entryPath", plugin.EntryPath, "name", plugin.Name)
	}
}

// LoadPlugin 加载单个插件。对「已加载」幂等。
//
// 「一个 entryPath 同时只能有一次加载」这个不变式以前没人守：启动期 loadPlugins 与
// HTTP/音源触发的懒加载 EnsureLoaded 会撞车，第二次 create env 报
// "env jsplugin-xxx already exists"，还顺手把插件 DB 状态刷成 error，
// 之后 health 自愈每轮都再撞一次、永不成功。现在由 m.mu 串行 + 开头的幂等检查兜住：
// 后到的那次看到 services map 里已有 service 就直接成功返回。
//
// 刻意**不**在这里套 singleflight。EnsureLoaded 有它自己的 loadGroup，而两者的返回契约
// 不同（EnsureLoaded 要返回 *JSService 并按 DB status 拒绝，LoadPlugin 只报成败且刻意
// 不看 DB status——health 自愈依赖这一点）。共用同一个 group + 同一个 key 会让二者互相
// 拿到对方的返回值：EnsureLoaded 的 follower 拿到 nil 后做类型断言直接 panic，
// LoadPlugin 的 follower 则会拿到 ErrPluginDisabled 之类而误判失败。
// 见 load_race_test.go。
func (m *Manager) LoadPlugin(ctx context.Context, plugin *JSPlugin) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 幂等：已加载就直接成功返回。JS 环境的 envID 全局唯一，重复创建必然失败，
	// 而"已经加载好了"本身不是错误——热更新/Enable 等需要真正重载的路径都会先 UnloadPlugin。
	if _, ok := m.services.Load(plugin.EntryPath); ok {
		slog.Debug("js plugin already loaded, skip", "entryPath", plugin.EntryPath)
		return nil
	}

	// 确保插件数据目录存在
	dataDir := m.pluginsDataDir
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return fmt.Errorf("create plugins data dir: %w", err)
	}

	// 1. 创建 JSService
	service := NewJSService(plugin, m.scheduler, m.jsManager)

	// 2. 创建并关联 BridgeHandler
	bridgeHandler := NewBridgeHandler(service, dataDir, m.db, m.songDownloader, m.songService, m.playlistService, m.songTagService, m.metadataRefresher, m.pluginToken, m.getPort(), m.basePath)
	bridgeHandler.lookupLyrics = m.SearchLyrics
	bridgeHandler.lookupCover = m.SearchCover
	bridgeHandler.onPlayEventRegister = m.RegisterPlayEvent
	bridgeHandler.onPlayEventUnregister = m.UnregisterPlayEvent
	bridgeHandler.onPlaylistSongsChangeRegister = m.RegisterPlaylistSongsChange
	bridgeHandler.onPlaylistSongsChangeUnregister = m.UnregisterPlaylistSongsChange
	bridgeHandler.onLyricProviderRegister = m.RegisterLyricProvider
	bridgeHandler.onLyricProviderUnregister = m.UnregisterLyricProvider
	bridgeHandler.onCoverProviderRegister = m.RegisterCoverProvider
	bridgeHandler.onCoverProviderUnregister = m.UnregisterCoverProvider
	// A lazy reload must re-register, but a provider returning with the same
	// protocol must not invalidate the snapshot that woke it.
	knownVersion, _ := m.mediaPlayerProviders.Load(plugin.EntryPath)
	bridgeHandler.onMediaPlayerProviderRegister = func(entry string, version int) {
		if previous, loaded := m.mediaPlayerProviders.Swap(entry, version); (loaded && previous != version) || (!loaded && knownVersion != version) {
			m.mediaPlayerChanged()
		}
	}
	bridgeHandler.onMediaPlayerChange = func(entry string) {
		if _, registered := m.mediaPlayerProviders.Load(entry); registered {
			m.mediaPlayerChanged()
		}
	}
	// transcode.* 复用宿主 FFmpeg 路径与转码预算（seekStreamSem）。
	bridgeHandler.SetCacheService(m.cacheService)
	service.bridgeHandler = bridgeHandler

	// 2.5 清理同 pluginID 的残留 JS 环境。
	// 走到这里已经确认 services map 里没有这个 entryPath，因此 jsManager 里任何属于该
	// pluginID 的 env 都是孤儿（上一次加载在建好 env 之后失败、或进程内的历史残留）：
	// UnloadPlugin 找不到它们，而 CreateEnv 遇到同名 envID 只会报错不会覆盖，
	// 结果是该插件此后永远加载不了、只能重启进程。这一步让这种状态可自愈。
	// 无残留时是返回 nil 的空操作。
	if err := m.jsManager.DestroyPluginEnvs(plugin.ID); err != nil {
		slog.Warn("cleanup stale plugin envs failed", "entryPath", plugin.EntryPath, "error", err)
	}

	// 3. 加载插件（读取 ZIP、校验 hash、创建 JS 环境）
	if err := service.Load(m.pluginsDir, dataDir); err != nil {
		// Load 内部可能已经建好 JS 环境后才失败（如 SetBridgeCallback）。不回收就会留下
		// 一个 services map 里没有对应 service 的孤儿 env：UnloadPlugin 找不到它、也没有按
		// envID 直接销毁的入口，之后所有加载都永久报 "env already exists"，只能重启进程。
		//
		// 这里刻意不用 service.Stop()：JSService 的初始状态是 ServiceStatusStopped，而
		// Load 要到最后一步才置为 Ready，所以 Load 中途失败时 Stop() 会在开头直接 return nil，
		// 什么也不销毁。直接按 pluginID 批量回收，env 尚未创建时是安全的空操作。
		if destroyErr := m.jsManager.DestroyPluginEnvs(plugin.ID); destroyErr != nil {
			slog.Warn("rollback destroy plugin envs failed", "entryPath", plugin.EntryPath, "error", destroyErr)
		}
		return fmt.Errorf("load plugin %q: %w", plugin.EntryPath, err)
	}

	// 4. 更新 DB 中的 hash
	if err := m.repo.UpdateHashes(ctx, plugin.ID, plugin.ZipHash, plugin.EntryHash, plugin.FileModTime); err != nil {
		slog.Warn("update plugin hashes failed", "entryPath", plugin.EntryPath, "error", err)
	}

	// 5. 在 scheduler 中注册 service
	if err := m.scheduler.RegisterService(plugin.EntryPath, service, 0); err != nil {
		// service.Load 已经建好了 JS 环境，这里失败必须回滚——否则 env 留在 jsManager 里
		// 而 services map 里没有对应 service，UnloadPlugin 找不到它、也没有按 envID 直接销毁的
		// 入口，之后所有加载都永久报 "env already exists"，只能重启进程。
		if stopErr := service.Stop(); stopErr != nil {
			slog.Warn("rollback stop service failed", "entryPath", plugin.EntryPath, "error", stopErr)
		}
		return fmt.Errorf("register service %q: %w", plugin.EntryPath, err)
	}

	// 6. 新 VM 必须在 onInit 中恢复成员订阅，重新执行当前权限检查。
	// 旧身份仅用于触发空闲唤醒，不能让热更新后的插件继承已撤销的权限。
	m.playlistSongsSubscribers.Delete(plugin.EntryPath)
	m.mediaPlayerProviders.Delete(plugin.EntryPath)
	// 调用 service.Init()
	if err := service.Init(); err != nil {
		slog.Warn("plugin init failed", "entryPath", plugin.EntryPath, "error", err)
		// Init 失败不算致命错误，插件仍可响应请求
	}

	if _, registered := m.mediaPlayerProviders.Load(plugin.EntryPath); knownVersion != nil && !registered {
		m.mediaPlayerChanged()
	}
	// 7. 存入 services map
	m.services.Store(plugin.EntryPath, service)

	return nil
}

// UnloadPlugin 卸载单个插件
func (m *Manager) UnloadPlugin(ctx context.Context, entryPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	value, ok := m.services.Load(entryPath)
	if !ok {
		return fmt.Errorf("service %q not found", entryPath)
	}

	service := value.(*JSService)

	// 从 scheduler 注销
	if err := m.scheduler.UnregisterService(entryPath, 10*time.Second); err != nil {
		slog.Warn("unregister service failed", "entryPath", entryPath, "error", err)
	}

	// 停止服务
	if err := service.Stop(); err != nil {
		slog.Warn("stop service failed", "entryPath", entryPath, "error", err)
	}

	// 从 map 中移除
	m.services.Delete(entryPath)

	// 注意：这里**不**清理 playEventSubscribers / playlistSongsSubscribers / lyricProviders / coverProviders。
	// UnloadPlugin 也用于空闲驱逐场景(health.checkIdle)，此时插件在 DB 仍为 active，
	// 只是临时卸了 VM 省资源。若在这里删掉这些身份，驱逐后：
	//   - 播放事件广播遍历不到该插件且不会尝试唤醒，播放记录静默断流（统计类插件丢数据）；
	//   - SearchLyrics 遍历到空集合会直接返回 "no lyrics found"，再也不会经 InvokeHTTP→
	//     EnsureLoaded 把插件唤醒(#303)。
	// 真正需要撤销身份的两条路径各自显式处理：
	//   - 用户在插件里关闭歌词 → JS unregisterProvider → UnregisterLyricProvider；
	//     JS offPlayEvent → UnregisterPlayEvent；
	//   - 用户禁用插件 → DisablePlugin 显式 Delete；删除插件 → handleDelete 显式 Delete。
	// 已删除/禁用的残留项也会在 BroadcastPlayEvent / SearchLyrics / SearchCover 中惰性清理。
	// 注意 UnloadPlugin 对"根本不在内存"的插件会提前返回（service not found），所以
	// 驱逐后执行禁用/删除时上面这条路走不到，显式 Delete 不能省。

	return nil
}

// ReloadPlugin 重载插件（unload + 清除字节码缓存 + load）
func (m *Manager) ReloadPlugin(ctx context.Context, entryPath string) error {
	// 先获取插件信息
	plugin, err := m.repo.GetByEntryPath(ctx, entryPath)
	if err != nil {
		return fmt.Errorf("get plugin by entry_path %q: %w", entryPath, err)
	}

	// 卸载（忽略 not found 错误，因为可能尚未加载）
	_ = m.UnloadPlugin(ctx, entryPath)

	// 清除字节码缓存（强制下次加载时重新编译）
	cacheDir := filepath.Join(m.pluginsDataDir, entryPath, "cache")
	os.RemoveAll(cacheDir)

	// 重新加载
	if err := m.LoadPlugin(ctx, plugin); err != nil {
		return err
	}
	m.RefreshPublicPaths()
	return nil
}

// EnablePlugin 启用插件（更新状态 + 加载）
func (m *Manager) EnablePlugin(ctx context.Context, id int64) error {
	plugin, err := m.repo.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("get plugin by id %d: %w", id, err)
	}

	// 先卸载可能残留的旧环境（如从 error 状态重新启用时）
	_ = m.UnloadPlugin(ctx, plugin.EntryPath)

	// 更新数据库状态
	if err := m.repo.UpdateStatus(ctx, id, JSPluginStatusActive); err != nil {
		return fmt.Errorf("update plugin status: %w", err)
	}

	// 加载插件
	if err := m.LoadPlugin(ctx, plugin); err != nil {
		// 加载失败，回滚状态
		_ = m.repo.UpdateStatus(ctx, id, JSPluginStatusError)
		return fmt.Errorf("load plugin: %w", err)
	}

	// 用户主动开启视为对此插件的"信任重置"：清空自愈退避计数，
	// 万一后续再次进入 error 状态时从最短的 1 分钟重新开始尝试，而不是沿用上次的长延迟。
	if m.healthChecker != nil {
		m.healthChecker.ClearRecovery(plugin.EntryPath)
	}

	m.RefreshPublicPaths()
	return nil
}

// DisablePlugin 禁用插件（卸载 + 更新状态）
func (m *Manager) DisablePlugin(ctx context.Context, id int64) error {
	plugin, err := m.repo.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("get plugin by id %d: %w", id, err)
	}

	// 卸载插件
	_ = m.UnloadPlugin(ctx, plugin.EntryPath)

	// 撤销各提供者/订阅者身份：UnloadPlugin 出于空闲驱逐考虑不再清理这些集合，
	// 但禁用是用户主动、持久的意图，必须在这里显式移除，避免广播/搜索反复尝试唤醒已禁用插件。
	// 对已被空闲驱逐的插件 UnloadPlugin 提前返回，这里的显式 Delete 是唯一清理机会。
	m.lyricProviders.Delete(plugin.EntryPath)
	m.coverProviders.Delete(plugin.EntryPath)
	if _, ok := m.mediaPlayerProviders.LoadAndDelete(plugin.EntryPath); ok {
		m.mediaPlayerChanged()
	}
	m.playEventSubscribers.Delete(plugin.EntryPath)
	m.playlistSongsSubscribers.Delete(plugin.EntryPath)

	// 清理自愈/唤醒计划，避免 disable 后被自动恢复或唤醒。
	if m.healthChecker != nil {
		m.healthChecker.cancelWakeup(plugin.EntryPath)
		m.healthChecker.ClearRecovery(plugin.EntryPath)
	}

	// 更新数据库状态
	if err := m.repo.UpdateStatus(ctx, id, JSPluginStatusInactive); err != nil {
		return fmt.Errorf("update plugin status: %w", err)
	}

	m.RefreshPublicPaths()
	return nil
}

// GetService 获取运行中的服务
func (m *Manager) GetService(entryPath string) (*JSService, bool) {
	value, ok := m.services.Load(entryPath)
	if !ok {
		return nil, false
	}
	return value.(*JSService), true
}

// IsPluginBusy 询问插件此刻重载是否会打断正在进行的事（见 JSService.QueryBusy）。
//
// 刻意用 GetService 而非 EnsureLoaded：没加载的插件没有正在进行的事，
// 为了问一句"忙不忙"反而把空闲驱逐掉的插件唤起来是本末倒置。
func (m *Manager) IsPluginBusy(entryPath string) (bool, string) {
	svc, ok := m.GetService(entryPath)
	if !ok {
		return false, ""
	}
	return svc.QueryBusy()
}

// EnsureLoaded 确保插件已加载并返回其 Service。
//
// 用于请求路径的"按需懒加载"：
//   - services 中已有 → 直接返回。
//   - DB 中存在且 status=active 但 services 缺失（被 idle eviction 卸载） → 触发 LoadPlugin 后返回。
//   - status=inactive → 返回 ErrPluginDisabled，路由响应 403。
//   - status=error → 返回 ErrPluginErrorState，路由响应 503，由 HealthChecker 的指数退避自愈机制负责恢复。
//   - DB 中不存在 → 返回 ErrPluginNotFound。
//
// 并发去重：用 singleflight 按 entryPath 合并同时进入的多次 LoadPlugin，
// 防止 50 个请求并发触发空闲驱逐插件时同时跑 50 次 hash 校验/scheduler 注册。
func (m *Manager) EnsureLoaded(ctx context.Context, entryPath string) (*JSService, error) {
	// 快速路径：已加载直接返回。
	if svc, ok := m.GetService(entryPath); ok {
		return svc, nil
	}

	// singleflight 去重：同 key 的并发只跑一次 fn，其余等待复用结果。
	v, err, _ := m.loadGroup.Do(entryPath, func() (any, error) {
		// 双检查：抢到 singleflight 之前可能已被另一个请求加载完。
		if svc, ok := m.GetService(entryPath); ok {
			return svc, nil
		}

		plugin, err := m.repo.GetByEntryPath(ctx, entryPath)
		if err != nil {
			// repo 对缺失记录返回 database.ErrNotFound（不包装 sql.ErrNoRows），
			// 两者都要映射成 ErrPluginNotFound，否则调用方的惰性清理
			// （SearchLyrics/SearchCover/BroadcastPlayEvent）对已删除插件永不生效。
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, database.ErrNotFound) {
				return nil, ErrPluginNotFound
			}
			return nil, fmt.Errorf("get plugin by entry_path %q: %w", entryPath, err)
		}
		if plugin == nil {
			return nil, ErrPluginNotFound
		}

		switch plugin.Status {
		case JSPluginStatusInactive:
			return nil, ErrPluginDisabled
		case JSPluginStatusError:
			return nil, ErrPluginErrorState
		case JSPluginStatusActive:
			// 期望路径：DB active 但未加载（idle eviction）→ 重新加载。
			// LoadPlugin 自身不套 singleflight，所以这里在 loadGroup.Do 内部调它不会自我死锁。
			start := time.Now()
			if err := m.LoadPlugin(ctx, plugin); err != nil {
				return nil, fmt.Errorf("lazy load plugin %q: %w", entryPath, err)
			}
			slog.Info("plugin lazy loaded on demand",
				"plugin", entryPath,
				"costMs", time.Since(start).Milliseconds(),
			)
			svc, ok := m.GetService(entryPath)
			if !ok {
				return nil, fmt.Errorf("plugin %q lazy-loaded but service still missing", entryPath)
			}
			return svc, nil
		default:
			return nil, fmt.Errorf("plugin %q has unknown status %q", entryPath, plugin.Status)
		}
	})
	if err != nil {
		return nil, err
	}
	return v.(*JSService), nil
}

// ListServices 列出所有运行中的服务
func (m *Manager) ListServices() []*JSService {
	var result []*JSService
	m.services.Range(func(key, value interface{}) bool {
		result = append(result, value.(*JSService))
		return true
	})
	return result
}

// RegisterPlayEvent 将插件注册为播放事件订阅者
func (m *Manager) RegisterPlayEvent(entryPath string) {
	m.playEventSubscribers.Store(entryPath, true)
	slog.Info("plugin registered for play events", "plugin", entryPath)
}

// UnregisterPlayEvent 取消插件的播放事件订阅
func (m *Manager) UnregisterPlayEvent(entryPath string) {
	m.playEventSubscribers.Delete(entryPath)
	slog.Info("plugin unregistered from play events", "plugin", entryPath)
}

// RegisterLyricProvider 将插件注册为歌词提供者
func (m *Manager) RegisterLyricProvider(entryPath string) {
	m.lyricProviders.Store(entryPath, true)
	slog.Info("plugin registered as lyric provider", "plugin", entryPath)
}

// UnregisterLyricProvider 取消插件的歌词提供者注册
func (m *Manager) UnregisterLyricProvider(entryPath string) {
	m.lyricProviders.Delete(entryPath)
	slog.Info("plugin unregistered as lyric provider", "plugin", entryPath)
}

// SearchLyrics 遍历已知歌词提供者插件，通过 InvokeHTTP 调用其 /lyric-search 端点。
// 第一个返回非空歌词的结果即停止。
//
// lyricProviders 是"已知歌词提供者"集合(见字段注释)，其中的插件可能因空闲驱逐已不在内存；
// InvokeHTTP 内部会 EnsureLoaded 把它重新唤醒(#303)。若某项对应的插件已被禁用/删除，
// EnsureLoaded 返回 ErrPluginDisabled/ErrPluginNotFound，此处顺手从集合惰性清理该残留项。
func (m *Manager) SearchLyrics(ctx context.Context, title, artist, album string, duration float64, fingerprint string, isrc string) (*models.LyricPayload, error) {
	query := url.Values{
		"title":    {title},
		"artist":   {artist},
		"album":    {album},
		"duration": {strconv.FormatFloat(duration, 'f', 1, 64)},
	}
	if fingerprint != "" {
		query.Set("fingerprint", fingerprint)
	}
	if isrc != "" {
		query.Set("isrc", isrc)
	}

	var result *models.LyricPayload
	m.lyricProviders.Range(func(key, _ interface{}) bool {
		entryPath := key.(string)
		searchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()

		statusCode, _, body, err := m.InvokeHTTP(searchCtx, entryPath, "GET", "/lyric-search", query, nil)
		if err != nil {
			// 插件已禁用/删除 → 该项永远唤醒不了，从已知集合移除，避免每次搜索都白试一遍。
			if errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrPluginNotFound) {
				m.lyricProviders.Delete(entryPath)
			}
			slog.Debug("lyric search failed", "plugin", entryPath, "error", err)
			return true
		}
		if statusCode != http.StatusOK || len(body) == 0 {
			return true
		}

		var payload models.LyricPayload
		if err := json.Unmarshal(body, &payload); err != nil || payload.IsEmpty() {
			return true
		}
		result = &payload
		return false
	})

	if result != nil {
		return result, nil
	}
	return nil, errors.New("no lyrics found from any provider")
}

// HasLyricProvider 报告当前是否存在已知的歌词提供者插件。
// 供 models.LyricURLPath 判断：仅当有歌词插件时，才对本地无歌词歌曲放行歌词 URL，
// 让客户端发起 /songs/{id}/lyric 请求触发自动搜索(#303)。无歌词插件时不放行，
// 避免客户端对全库无歌词歌发出注定 404 的请求。
func (m *Manager) HasLyricProvider() bool {
	has := false
	m.lyricProviders.Range(func(_, _ interface{}) bool {
		has = true
		return false
	})
	return has
}

// HasPlayEventSubscriber 报告指定插件当前是否已订阅播放事件。
// 供测试断言与后续 keep-alive 策略（如把播放事件订阅者视为常驻候选）使用。
func (m *Manager) HasPlayEventSubscriber(entryPath string) bool {
	_, ok := m.playEventSubscribers.Load(entryPath)
	return ok
}

// RegisterCoverProvider 将插件注册为封面提供者
func (m *Manager) RegisterCoverProvider(entryPath string) {
	m.coverProviders.Store(entryPath, true)
	slog.Info("plugin registered as cover provider", "plugin", entryPath)
}

// UnregisterCoverProvider 取消插件的封面提供者注册
func (m *Manager) UnregisterCoverProvider(entryPath string) {
	m.coverProviders.Delete(entryPath)
	slog.Info("plugin unregistered as cover provider", "plugin", entryPath)
}

// SearchCover 遍历已知封面提供者插件，通过 InvokeHTTP 调用其 /cover-search 端点。
// 第一个返回非空封面 URL 的结果即停止。语义与 SearchLyrics 完全一致。
func (m *Manager) SearchCover(ctx context.Context, title, artist, album string, fingerprint string, isrc string) (string, error) {
	query := url.Values{
		"title":  {title},
		"artist": {artist},
		"album":  {album},
	}
	if fingerprint != "" {
		query.Set("fingerprint", fingerprint)
	}
	if isrc != "" {
		query.Set("isrc", isrc)
	}

	var result string
	m.coverProviders.Range(func(key, _ interface{}) bool {
		entryPath := key.(string)
		searchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()

		statusCode, _, body, err := m.InvokeHTTP(searchCtx, entryPath, "GET", "/cover-search", query, nil)
		if err != nil {
			if errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrPluginNotFound) {
				m.coverProviders.Delete(entryPath)
			}
			slog.Debug("cover search failed", "plugin", entryPath, "error", err)
			return true
		}
		if statusCode != http.StatusOK || len(body) == 0 {
			return true
		}

		var payload struct {
			CoverURL string `json:"cover_url"`
		}
		if err := json.Unmarshal(body, &payload); err != nil || payload.CoverURL == "" {
			return true
		}
		result = payload.CoverURL
		return false
	})

	if result != "" {
		return result, nil
	}
	return "", errors.New("no cover found from any provider")
}

// HasCoverProvider 报告当前是否存在已知的封面提供者插件。
func (m *Manager) HasCoverProvider() bool {
	has := false
	m.coverProviders.Range(func(_, _ interface{}) bool {
		has = true
		return false
	})
	return has
}

// BroadcastPlayEvent 向所有已订阅的插件异步发送播放事件
// BroadcastPlayEvent 向所有已订阅的插件异步发送播放事件。
// 订阅者可能已被空闲驱逐（service 不在内存）：为避免播放记录静默丢失，
// 这里经 EnsureLoaded 把 active 状态的订阅者拉起再投递——与歌词/封面 provider
// 的懒唤醒(#303)同策略。EnsureLoaded 按 DB status 门控，禁用/删除/error 的插件
// 不会被拉起，残留订阅在此惰性清理。
func (m *Manager) BroadcastPlayEvent(song *PlayEventSong, eventType, source string) {
	eventData := &PlayEventData{
		Type:      eventType,
		Song:      *song,
		Source:    source,
		Timestamp: time.Now().UnixMilli(),
	}

	m.playEventSubscribers.Range(func(key, _ interface{}) bool {
		entryPath := key.(string)
		if _, ok := m.GetService(entryPath); !ok {
			// 已订阅但未加载：同步拉起后再投递。调用方（music.go 的播放上报）
			// 已在独立 goroutine 里广播，不会阻塞 204 响应；Range 内同步执行
			// 保证同一插件的事件按广播顺序入队；singleflight 合并并发唤醒。
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, err := m.EnsureLoaded(ctx, entryPath)
			cancel()
			if err != nil {
				if errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrPluginNotFound) {
					// 插件已禁用/删除，订阅项永远唤醒不了，惰性移除
					m.playEventSubscribers.Delete(entryPath)
				}
				slog.Debug("broadcast play event: lazy load failed",
					"plugin", entryPath, "error", err)
				return true
			}
		}
		if err := m.scheduler.Send(&Message{
			Type:   MsgPlayEvent,
			Target: entryPath,
			Data:   eventData,
		}); err != nil {
			slog.Debug("broadcast play event: send failed",
				"plugin", entryPath, "error", err)
		}
		return true
	})
}

// Close 关闭管理器（停止所有服务）
func (m *Manager) Close() error {
	if m.playlistEventsCancel != nil {
		m.playlistEventsCancel()
	}
	// 先广播 JS 关闭信号：让 ExecuteJSAndWaitEvents（批量加载音源时的 polling）
	// 等阻塞操作尽快退出，释放 env.mu，避免后续 service.Stop → Deinit → ExecuteJS
	// 死等主 env 锁，导致 Ctrl+C 卡死。
	if m.jsManager != nil {
		m.jsManager.SignalShutdown()
	}

	// 等待事件分发退出，防止关闭期间继续懒加载插件。
	if m.playlistEventsDone != nil {
		<-m.playlistEventsDone
	}

	// 停止健康检查
	if m.healthChecker != nil {
		m.healthChecker.Stop()
	}

	// 取消内部 context（停止热更新监控等后台 goroutine）
	if m.cancelFunc != nil {
		m.cancelFunc()
	}

	// 停止所有服务
	m.services.Range(func(key, value interface{}) bool {
		entryPath := key.(string)
		service := value.(*JSService)

		// 从 scheduler 注销
		_ = m.scheduler.UnregisterService(entryPath, 5*time.Second)

		// 停止服务
		_ = service.Stop()

		m.services.Delete(key)
		return true
	})

	// 关闭 scheduler
	if err := m.scheduler.Close(); err != nil {
		slog.Warn("close scheduler failed", "error", err)
	}

	// 关闭 JS 运行时管理器
	if m.jsManager != nil {
		if err := m.jsManager.Close(); err != nil {
			slog.Warn("close js manager failed", "error", err)
		}
	}

	slog.Info("JS plugin manager closed")
	return nil
}

// logPluginStaticURLs 打印插件的静态页面访问 URL（含 access_token）
// 基于 synced 列表遍历，不依赖插件是否 active（静态文件访问不需要插件运行）
func (m *Manager) logPluginStaticURLs(plugins []*JSPlugin) {
	if len(plugins) == 0 {
		return
	}

	port := m.getPort()

	for _, plugin := range plugins {
		// 检查插件是否有 static/index.html
		staticIndex := filepath.Join(m.pluginsDataDir, plugin.EntryPath, "static", "index.html")
		if _, err := os.Stat(staticIndex); err != nil {
			continue
		}

		url := fmt.Sprintf("http://localhost:%s/api/v1/jsplugin/%s", port, plugin.EntryPath)
		if m.pluginToken != "" {
			url += "?access_token=" + m.pluginToken
		}
		slog.Info("JS plugin static page available", "plugin", plugin.EntryPath, "url", url)
	}
}

// getPort 返回服务器监听端口，未配置时使用默认端口
func (m *Manager) getPort() string {
	m.portMu.RLock()
	port := m.port
	m.portMu.RUnlock()
	if port != "" {
		return port
	}
	return "58091"
}
