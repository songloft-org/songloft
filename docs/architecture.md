# Songloft 项目架构说明

Songloft 是一个自托管的本地音乐服务器，采用前后端分离架构。支持两种运行模式：**服务器模式**（独立部署 Go 后端）和 **Bundle 本地模式**（Go 后端随客户端安装，无需单独部署服务器）。后端 Release 固定主仓库与客户端子模块完整 SHA，统一发布 Flutter Bundle 和 Lynx Bundle；标准版、HarmonyOS 和 Web 继续由各自客户端 Release 发布。

服务器模式支持 Flutter、ReactLynx、官方 Electron Desktop 与 Android TV 客户端。Flutter Bundle 覆盖 Android/iOS/macOS/Windows/Linux，Lynx Bundle 覆盖 Android/iOS/Windows/macOS。Lynx 桌面 Bundle 在后端 CI 完成打包，设备安装和播放待验收。下方的客户端架构图描述 Flutter 客户端自身的架构。

## 架构文档导航

- **[后端架构](./architecture_backend.md)** - Go 后端 API 服务详细架构
- **[前端架构](./architecture_frontend.md)** - Flutter 跨平台前端详细架构
- **[客户端选择](./clients.md)** - Flutter、Lynx、Electron Desktop 与 TV 的平台、能力和下载入口
- **[Lynx 客户端](./player-lynx/index.md)** - 安装、构建、测试与独立发版指南
- **[Bundle 模式](./bundle-mode.md)** - Lynx 本地模式、包体来源和登录/设置入口
- **[颜色系统](./color_system.md)** - Material 3 颜色体系和主题规范
- **[快速开始](./quick-start.md)** - 快速上手指南（由 README.md 同步生成）

## 整体架构

```
┌──────────────────────────────────────────────────────────────┐
│  Flutter 跨平台前端                                          │
│  /clients/player-flutter (独立仓库: github.com/songloft-org/songloft-player-flutter) │
│  ┌──────────┐ ┌──────────┐ ┌──────────┐ ┌──────────┐       │
│  │ Android  │ │   iOS    │ │  macOS   │ │ Windows  │       │
│  └──────────┘ └──────────┘ └──────────┘ └──────────┘       │
│  ┌──────────┐ ┌──────────────────────────────────────┐      │
│  │  Linux   │ │  Web (嵌入 Go 二进制 / 独立部署)      │      │
│  └──────────┘ └──────────────────────────────────────┘      │
│  状态: Riverpod  路由: GoRouter  音频: just_audio            │
│  Bundle 本地模式: 内嵌 Go 后端，无需外部服务器               │
└──────────────────────────────────────────────────────────────┘
                        │
          ┌─────────────┴─────────────┐
          │                           │
   服务器模式 (HTTP)          Bundle 本地模式
   JWT Bearer Token      (MethodChannel/子进程)
          │               127.0.0.1:<port>
          │                           │
┌──────────────────────────────────────────────────────────────┐
│                   Go 后端 (Chi v5)                           │
│  ┌──────────┐ ┌──────────┐ ┌────────────────────┐ ┌──────┐ │
│  │ Handlers │→│ Services │→│ Repository/UoW     │→│SQLite│ │
│  └──────────┘ └──────────┘ │  (sqlc + squirrel) │ └──────┘ │
│                            └────────────────────┘          │
│                            goose migrations 启动自动 Up      │
│  ┌──────────┐ ┌──────────┐ ┌──────────┐                    │
│  │ JSPlugin │ │JS Runtime│ │  Cache   │                    │
│  │ Manager  │ │ (QuickJS)│ │ Service  │                    │
│  └──────────┘ └──────────┘ └──────────┘                    │
│  Static: embed.FS (Lynx Web) + SPA 路由回退              │
│  Monitoring: Tracely (心跳 + 安装/升级统计 + panic 捕获)     │
└──────────────────────────────────────────────────────────────┘
                        │
┌──────────────────────────────────────────────────────────────┐
│              SQLite 数据库 (modernc.org/sqlite)              │
│              纯 Go CGO-free 实现，无需外部依赖               │
└──────────────────────────────────────────────────────────────┘
```

## 技术栈概览

### 后端

| 技术 | 版本 | 说明 |
|------|------|------|
| Go | 1.26+ | 后端语言 |
| Chi | v5.2.4 | HTTP 路由框架 |
| SQLite | modernc.org/sqlite v1.49.1 | 纯 Go 数据库驱动 |
| goose | v3 | SQL schema 迁移（启动时自动 Up） |
| sqlc | - | 固定 SQL 生成类型安全 Go 代码（CLI） |
| squirrel | v1.5 | 动态 SQL 构造（变长 WHERE/SET/ORDER） |
| JWT | golang-jwt/jwt v5 | 双 Token 认证 |
| QuickJS | modernc.org/quickjs | JS 运行时（JS 插件沙盒） |
| hanxi/tag | - | 音频元数据读写 |
| ffprobe | 可选 | 音频技术参数 |
| Tracely | v1.1.3 | 监控上报（心跳、安装/升级统计、panic 捕获） |

### Flutter 前端

| 技术 | 版本 | 说明 |
|------|------|------|
| Flutter | 3.41+ | 跨平台 UI 框架 |
| Dart | 3.7+ | 编程语言 |
| Riverpod | ^3.1.0 | 状态管理 |
| GoRouter | ^17.1.0 | 声明式路由 |
| Dio | ^5.7.0 | HTTP 客户端 |
| just_audio | ^0.10.5 | 音频播放引擎 |
| audio_service | ^0.18.17 | 系统通知栏控制 |
| Material 3 | - | UI 设计系统 |

## 项目目录结构

```
songloft/
├── main.go                     # 主程序入口
├── web_embed.go                # 完整版（嵌入 Lynx Web，build tag: !lite）
├── web_embed_lite.go           # 精简版（空 embed.FS，build tag: lite）
├── mobile/                     # gomobile 绑定入口（Bundle 本地模式）
│   └── mobile.go               # 导出 Start/Stop/IsRunning/GetPort 供移动端调用
├── Makefile                    # 构建和测试命令
├── go.mod                      # Go 模块定义（Go 1.26）
├── Dockerfile                  # Docker 配置
├── internal/                   # 后端核心代码
│   ├── app/                    # 应用初始化、路由注册、静态文件服务、source 适配
│   ├── config/                 # 配置类型定义
│   ├── handlers/               # HTTP 请求处理器
│   ├── middleware/             # JWT 认证中间件
│   ├── models/                 # 数据模型和常量
│   ├── database/               # SQLite 数据库层（Repository + UnitOfWork + sqlc + goose 迁移 + testutil）
│   ├── services/               # 业务逻辑层（含 source/ 子包：fetcher / resolver / validator / orchestrator / metrics）
│   ├── jsplugin/               # JS 插件管理（生命周期、健康检查、热更新）
│   ├── jsruntime/              # QuickJS JavaScript 运行时
│   ├── httputil/               # 全局代理感知的 HTTP Transport / Client
│   ├── tracelycfg/             # Tracely 监控上报配置
│   └── version/                # 版本信息
├── pkg/                        # 公共包
│   └── tag/                    # 音频元数据读写库
├── clients/                    # 客户端集合
│   ├── player-flutter/         # Flutter 客户端（子模块）
│   │   └── lib/                # Dart 源码
│   │       ├── config/         # API 配置、部署模式
│   │       ├── core/           # 网络、路由、主题、存储、音频
│   │       ├── features/       # 功能模块（auth / startup / home / library / player / playlist / settings / jsplugin / dlna）
│   │       └── shared/         # 共享布局、模型、组件
│   ├── player-lynx/            # ReactLynx 客户端及默认 Web 前端
│   ├── player-build/           # Lynx Web 构建产物（go:embed 嵌入）
│   ├── themes/                 # 官方主题包仓库（子模块，在线主题目录源）
│   └── tv/                     # Android TV 客户端（子模块）
├── plugins/                    # 插件生态
│   ├── toolchain/              # JS 插件开发工具链（SDK + Builder + 脚手架）
│   └── src/                    # JS 插件源码集合（子模块，构建产物发布在各插件 GitHub Releases）
├── tools/                      # 独立工具
│   ├── tracely/                # 可观测监控工具（子模块，独立 Go 模块）
│   └── ffmpeg-builder/         # FFmpeg 构建器（子模块）
├── integrations/               # 第三方集成
│   ├── fnos/                   # 飞牛 fnOS FPK 打包
│   └── home-assistant/         # Home Assistant 加载项（子模块）
├── scripts/                    # 构建和发布脚本
└── docs/                       # 项目文档
```

<a id="build-system"></a>

## 构建系统

### 构建标签

| 命令 | 标签 | 说明 |
|------|------|------|
| `make run` | `-tags dev` | 开发模式，含 Swagger，嵌入前端 |
| `make build-prod` | 无标签 | 生产完整版（默认），嵌入 Lynx Web |
| `make build-prod-lite` | `-tags lite` | 生产精简版，不含前端 |
| `make build-go-mobile-android` | `-tags lite` | Go 后端编译为 Android .aar（gomobile bind） |
| `make build-go-mobile-ios` | `-tags lite,bundle_ffmpeg` | gomobile 将 Go 后端和已验证的 FFmpeg 静态库打包为 iOS .xcframework。设置 `SONGLOFT_FFMPEG_IOS_ASSET` 指向解包目录。 |
| `make build-go-desktop-{linux,windows,macos}` | `-tags lite` | Go 后端编译为桌面可执行文件（Bundle 用） |

### 构建参数与嵌入

- `VERSION` 与 `BUILD_TYPE` 正交：`VERSION=dev` 自动启用 `-tags dev`（含 Swagger + pprof），正式版为 `X.Y.Z`；`BUILD_TYPE=lite` 不嵌入前端，留空即完整版。**禁止** `BUILD_TYPE=dev` 之类的混合值
- 前端嵌入路径固定为 `clients/player-build/web-embedded`（**不是** `clients/player-flutter/build/web-embedded`）
- SPA 回退只对不存在且末段不含 `.` 的路径返回 `index.html`；缺失静态资源必须返回 404，不能返回 HTML 冒充 JS/JSON
- 子路径部署：启动时传 `-base-path /xxx` 或 `BASE_PATH=/xxx`；入口用 `http.StripPrefix` 剥离前缀，`embed.go` 运行时把 `<base href="/">` 替换为 `<base href="/xxx/">`；Lynx 宿主页通过 `webBaseUrl` 注入部署目录，供 API、Worker 和静态资源使用
- 完整版用 Node.js 22 + pnpm 11.15.1 构建 Lynx Web，显式应用引擎补丁并预压缩；`embedded-build.json` 分别记录客户端与服务器身份

### 前端构建

```bash
make build-frontend-web-embedded         # Lynx Web，默认嵌入版
make build-frontend-flutter-web-embedded # Flutter Web，备选嵌入版
make build-frontend-web                  # Flutter Web，独立部署版
make build-frontend-all                  # 当前系统支持的 Flutter 平台
```

<a id="docker-entrypoint"></a>

## Docker 入口与热替换

镜像内底包为 `/app/songloft`，持久化 data 卷运行 `/app/data/songloft`。容器启动时由 `scripts/docker-entrypoint.sh` 决定是否用底包覆盖 data：

**核心原则：底包代表用户意图；dev/release 通道或 full/lite 变体不一致时用底包覆盖。只有「同通道 + 同 BUILD_TYPE」才比较新旧：dev 按 Build Time，release 按版本号。**

前置分支：目标文件不存在时直接初始化；底包通道未知保留目标，目标通道未知用已识别底包替换；同为 stable 但任一版本未通过 `is_semver`（如自定义 tag）时按底包覆盖。

| 场景 | 行为 | 原因 |
|------|------|------|
| dev ↔ release 通道不同 | 替换 | 用户换了镜像通道 |
| BUILD_TYPE 不同（full↔lite） | 替换 | 用户换了镜像变体 |
| 同为 dev + 同类型 + 底包 Build Time > data Build Time | 替换 | dev 滚动构建按构建时间选最新 |
| 同为 dev + 同类型 + data Build Time >= 底包 Build Time | 不替换 | data 可能通过 API 在线升级过 |
| 同为 release + 同类型 + 底包版本 > data 版本 | 替换 | 正式版升级 |
| 同为 release + 同类型 + data 版本 >= 底包 | 不替换 | data 可能通过 API 在线升级过 |

非 root 运行（`PUID`/`PGID`）、`/app/data` 与 `/app/music` 的 chown 策略以及 `FIX_MUSIC_PERMISSIONS` 见[快速开始](quick-start.md)的 Docker 章节。默认不设置即保持 root 运行，与旧版本行为一致。

## 技术亮点

### 后端

1. **纯 Go 实现**：音频元数据提取、SQLite 驱动、QuickJS 运行时均为纯 Go 实现，无需 CGO，部署简单
2. **Bundle 本地模式**：通过 gomobile（移动端）或子进程（桌面端）将 Go 后端嵌入 Flutter 客户端，无需单独部署服务器即可使用
3. **JS 插件系统**：基于 QuickJS 的脚本插件架构，支持动态扩展音源能力，沙盒隔离 + 权限模型 + 健康检查 + 热更新
4. **JWT 双 Token**：Access Token + Refresh Token，支持令牌撤销和管理
5. **音乐缓存**：播放远程歌曲时流式代理给客户端并后台异步缓存，LRU 淘汰策略，支持自定义缓存目录和容量上限
6. **音频 tag 读写**：pkg/tag 在原 dhowden/tag 基础上扩展多格式写入（MP3 / FLAC / M4A·MP4 / OGG(.ogg/.oga) / APE / WAV / AIFF），纯 Go 无外部依赖
7. **资源代理**：内置 CORS 代理，含 SSRF 防护
8. **数据库驱动配置**：配置存储在 SQLite，支持 JSON 格式和 API 动态更新
9. **Tracely 监控**：心跳包、安装/升级统计、panic 捕获
10. **曲库分类浏览**：`GET /api/v1/songs/facets` 聚合艺术家/专辑等维度，配合 `/api/v1/settings/library-browse` 配置浏览行为
11. **视频容器扫描**：扫描支持格式已扩展到视频容器（mp4/mov/mkv/webm/avi/ts），含视频轨的文件用 ffprobe 探测并标记 `songs.is_video`

### 前端

1. **跨平台一致体验**：一套代码适配 6 个平台
2. **Bundle 本地模式**：内嵌 Go 后端，支持本地/远程双模式切换，无需服务器即可播放本地音乐
3. **三端响应式布局**：Mobile / Tablet / Desktop 自适应
4. **Feature-First 架构**：按功能模块组织，每个模块含 data / domain / presentation
5. **音频播放**：just_audio + audio_service，支持通知栏控制和后台播放
6. **歌词显示**：LRC 歌词解析和同步显示
7. **封面颜色提取**：从封面图片提取主色调用于动态配色
8. **TV 客户端**：推荐使用 [songloft-tv](https://github.com/songloft-org/songloft-tv)

## 数据库设计

### 表结构

| 表名 | 说明 | 关键字段 |
|------|------|---------|
| **songs** | 歌曲/电台 | type(local/remote/radio), title, artist, album, duration, file_path, url, cover_path, lyric, lyric_source, plugin_entry_path, source_data, dedup_key, cache_path, is_video |
| **playlists** | 歌单 | type(normal/radio), name, labels, cover_path, cover_url |
| **playlist_songs** | 歌单-歌曲关联 | playlist_id, song_id, position |
| **configs** | 系统配置 | key(唯一), value(JSON) |
| **auth_tokens** | 认证令牌 | token_id, token_type(access/refresh), expires_at, revoked_at |
| **js_plugins** | JS 插件信息 | name, version, entry_path, main, permissions, file_path, status(active/inactive/error), zip_hash, entry_hash |
| **plugin_storage** | JS 插件 KV 存储（`songloft.persistentStorage` 桥接） | plugin_entry_path, key(联合唯一), value |
| **play_history** | 播放历史（按播放上下文记忆） | context_type, context_key, song_id, played_at, play_count |
| **theme_packs** | 主题包（声明式 JSON） | theme_id(唯一), name, schema_version, raw_json |
| **song_tags** | 自定义标签 | name(唯一 NOCASE), color |
| **song_tag_links** | 标签-歌曲关联 | song_id, tag_id(联合主键) |
| **artists** | 歌手实体（规范化去重） | name, normalized_key(唯一) |
| **song_artists** | 歌曲-歌手关联 | song_id, artist_id, role(artist/album_artist), position |
| **personal_tokens** | 永久访问令牌 | token_hash, prefix, last_used_at, revoked_at |
| **playlist_progress** | 歌单续播状态 | playlist_id, song_id, position_ms, play_mode, completed, version |
| **media_player_clients** | 已注册的播放设备 | id, name, platform, revision, enabled |
| **playlist_create_requests** | 歌单创建请求的幂等记录 | request_id, request_hash, playlist_id |

### 索引设计

- 歌曲：类型、标题、艺术家、添加时间、file_path；(plugin_entry_path, dedup_key) 部分唯一索引(`WHERE dedup_key != ''`),用于网络歌曲按插件身份去重导入
- 歌单：类型、labels、name 唯一索引（全局唯一，DB 层兜底防重名）
- 歌单歌曲：playlist_id、position、song_id
- 配置：key
- 令牌：token_id、token_type、expires_at、revoked_at
- JS 插件：status、entry_path
- 插件存储：plugin_entry_path
- 播放历史：(context_type, context_key, played_at, id)
- 标签关联：tag_id
- 歌曲-歌手：artist_id、song_id

### 触发器

`songs`、`playlists`、`configs`、`js_plugins`、`plugin_storage` 和 `theme_packs` 通过触发器维护 `updated_at`。

### 初始化数据

- 内置歌单：收藏（id=1）、电台收藏（id=2），均带 `labels=["built_in"]`
- 默认配置：`music_path`、`cover_storage_path`、`scan_config`、`ffprobe_path`、`jwt_secret`、`source_validation`、`source_fallback`、`source_metrics`、`plugin_registries`、`scan_auto_create_playlists`
- `music_cache_config` 等不在迁移内预置，由对应 service 首次使用时按需写入

## 扩展性设计

### 易于添加新功能
- 新 API：在对应 handler 中添加方法 → 在 `routers.go` 注册路由
- 新模型：在 `models/` 中定义 → 在 `database/` 中实现 CRUD
- 新服务：在 `services/` 中实现 → 通过构造函数注入到 handler
- 新插件：通过 JS 插件系统扩展（脚手架 `pnpm create songloft-plugin`），无需修改宿主代码

### 易于测试
- 数据库层走 `database/testutil.OpenMemoryDB(t)` 起 `:memory:` SQLite + 真实 Repository，避免手写 mock（已统一删除）
- service 注入接口而非具体类型，业务逻辑与 HTTP 处理分离
- 每个模块职责单一
- 完整的单元测试和集成测试

### 易于维护
- `internal/` 目录防止外部依赖内部实现
- 模块间低耦合
- 遵循 Go 社区标准和惯例
- 插件系统与核心功能解耦
