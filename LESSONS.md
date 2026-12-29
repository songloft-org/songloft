# 开发经验

保存主仓库与公共宿主契约的证据型经验；执行见 [AI 开发流程](docs/ai-development.md)。后续会话在相关任务前读取适用条目。客户端、插件和设备经验放所属子仓库。

## 记录与升级

- 每条含规则、范围、失败/修复证据、正确示例和独立事件日期；使用完整仓库引用与 commit SHA/链接。
- `Seen N×` 统计独立事件的不同日期，同一事故反复复盘不递增；三天后提出规范升级并标记权威位置。已有铁律、严重问题不等待三次。
- 不编造次数、修复状态或验证结果，与 [英文版](LESSONS.en.md) 同步，敏感信息脱敏。

## 条目

### COVER-003：远程封面回退前保留响应写入权

- 范围：songloft-org/songloft#658，基线 `3c4e67b`。旧实现遇到连接拒绝或 404 时没有调用提供者，还会把 200 HTML 页面当成图片返回。
- 复核时，空分块响应和伪装成图片的 HTML 仍能绕过类型检查。写响应头前检查状态和前 512 字节。只有原站明确返回 404 或 410 且替代图片传输成功时才替换远程歌曲的旧地址，写入时再次检查原地址和手动覆盖状态。
- 回读数据库发现 sqlc 混用匿名参数和命名参数导致更新未命中。统一使用命名参数后，连续两次请求只搜索一次，并发修改的封面保持不变。
- 同次复核中，`URL.Query()` 丢弃编码错误的插件筛选参数，返回了两个插件的 ID。三个歌曲列表接口改用 `url.ParseQuery`，`TestSongPluginEntryPathFilter` 验证错误编码返回 400。
- Seen 1× (2026-12-29)。本地 `TestSongCoverProviderFallback` 已验证。

### 实时转码流也要写缓存且不能被客户端断开取消

- 范围：本地/已缓存歌曲的 `/songs/{id}/play?format=mp3&quality=...` 与阻塞转码。基线 songloft-org/songloft `7a58a96` 的工作树：普通 GET 命中 `tryLiveTranscodeStream` 时只 pipe 不落盘，每次播放都重新 ffmpeg；生产 `GET /songs/{id}/play?format=mp3&quality=320` 反复 17–30 秒且缓存目录永远不生成 `.tc.*.mp3`，而 HEAD/prefetch 走阻塞 `GetOrTranscode` 才能落盘；阻塞任务又随调用者 ctx/切歌取消而被杀（日志 `ffmpeg exit: signal: killed` / `context canceled`）。
- 修复：完整从头、不变速、非部分 Range 的 mp3 实时流通过 Tee 写缓存临时文件，ffmpeg 正常结束后原子 rename 并登记 LRU；客户端断开用可断开 writer 继续排空 stdout，播放活动父 ctx 用 `context.WithoutCancel`，不再因 18s 超时丢掉整首转码。`GetOrTranscode` 转码任务放到脱离调用者 ctx 的 goroutine（绑定 `CacheService.shutdownCtx`）。部分 Range/seek/变速不落缓存。
- 本地验证：macOS arm64、Go 1.27.4（`-tags dev,lite`）、FFmpeg 9.0.2。真实 4 分钟 48kHz FLAC 与 MP3 夹具各请求两次：修复后首次实时流约 2.94s 并生成 `2.tc.norm-16.320k.mp3`，第二次 0.01s 命中且 `Cache-Control: public`；首个请求 0.15s 断开后后台约 2.9s 仍完成落盘。新增 4 项回归中 3 项在旧实现 overlay 下按预期失败（缓存未生成、断线无缓存、取消后任务被杀），部分 Range 不落缓存的保护用例新旧均通过。
- Seen 1× (2026-12-27)。状态：本地实现与验证完成，PR 待推送；生产部署脚本由用户执行。

### 验证直播首帧时保持转码输入打开

- [songloft-org/songloft-plugin-miot#173](https://github.com/songloft-org/songloft-plugin-miot/issues/173) 联调中，songloft-org/songloft `856f258` 对明确声明的 MPEG-TS/AAC 使用 `-analyzeduration 0`。FFmpeg 会自行选择分析时长。两秒低码率静音输入保持打开时，五秒内没有 MP3，先关闭输入的往返测试却能通过。Seen 1× (2026-12-25)。
- `eb330dd` 仅对该组合设为 1 微秒。用 `TestTranscodeRoundTripWithRealFFmpeg` 先读取 MP3，再关闭输入、排空输出并检查退出码。用 `TestPluginTranscodeInputAnalysis` 验证自动探测和其他组合的参数不变。

### Windows Bundle 解压 ZIP 时显式选择系统 tar.exe

- songloft-org/songloft `1fbf0a4` 的 [Flutter 构建](https://github.com/songloft-org/songloft/actions/runs/50813226253/job/156816482499) 报 `spawnSync unzip ENOENT`，[Lynx 构建](https://github.com/songloft-org/songloft/actions/runs/50812668602/job/156816718374) 报归档不安全。在没有 unzip 的模拟环境中，同一个正常 ZIP 复现了两种报错。Seen 1× (2026-12-21)。
- Windows 上用系统目录中的 bsdtar 列出条目、校验路径后再解压，例如 `tar.exe -tf asset.zip` 和 `tar.exe -xf asset.zip -C staging`。Git Bash 的 PATH 可能优先找到 GNU tar。单独报告命令失败，避免误判为路径非法。

### 用断线和入库失败分别验证插件安装

- [songloft-org/songloft#646](https://github.com/songloft-org/songloft/issues/646) 在基线 `e79f6f1` 上用慢速 HTTP 下载复现了客户端断线后上游取消。下载阶段尚未写盘。用真实 SQLite 触发器拒绝写入时，新装留下静态文件，更新则留下新版 ZIP 和静态文件、旧版数据库记录。Seen 1× (2026-12-20)。
- 后台安装的回归在服务端受理后丢弃提交响应，再用相同请求 ID 查回任务并核对上游只下载一次。安装包回归分别注入 INSERT 和 UPDATE 失败，并检查 ZIP、静态文件、数据库版本及暂存目录。

### 插件下载要用受保护的附件路由验证

- [songloft-org/songloft#642](https://github.com/songloft-org/songloft/issues/642) 的基线 `441032b` 把页面 URL 中的访问令牌放进 localStorage。真实临时后端的附件路由在只有浏览器凭据的请求中返回 401，携带页面 Bearer Token 后返回 200。保存文件沿用 WebView 同源 Cookie，并且只给同源 Songloft API 补页面令牌。回归同时检查跨源请求和已带访问令牌的 URL，确认没有附加 Authorization。Seen 1× (2026-12-20)。
- Lynx `cc0436c8` 和 Flutter `3a483242` 的工作树均在 Android 14 模拟器上通过插件页面点击保存。Downloads 中的 129 字节与受保护附件完全一致，系统取消回执为 `false`，HTTP 404 在打开保存对话框前报告失败。
- 同次原生 Lynx SDK 补验用独立的子 frame 插件包重复了保存、取消及 404 检查，并比对 Downloads 内的 129 字节。宿主只为同源 API 的初始请求附加页面所属会话的凭据。Android 原生传输测试还验证了重定向后的请求没有 Authorization。

### 插件调用预算要核对发布包的实际请求入口

- 排查 songloft-org/songloft#635 时，基线 `dcbf9d5` 的宿主支持超时请求头，但插件页面的公共辅助函数没有发送。Issue 补充日志中涉及的发行包使用自己的 `fetch` 调用导入路由，因此沿用宿主默认预算。修改公共 SDK 前先核对插件发布包实际使用的入口。 [Issue](https://github.com/songloft-org/songloft/issues/635)
- 验证宿主和客户端的预算时分别执行公共辅助函数和 Lynx 回退脚本，并检查调用者显式传入的上下限。宿主先按毫秒限制范围，再转换为 Go duration，避免超大整数溢出后落回短预算。Seen 1× (2026-12-14)。
- Linux 上用 Chromium 和实际后端模拟导入 320 首曲目。无超时头的对照请求约 30 秒收到 504，响应时歌单有 0 首，测试插件随后仍继续写入。走公共辅助函数的请求约 32 秒收到 200，曲目按输入顺序入列。验证超时时同时观察响应时和后台继续运行后的数据库状态。

### 并发分页压测使用部署对应的 SQLite 连接模式

- 排查 [songloft-org/songloft#634](https://github.com/songloft-org/songloft/issues/634) 时，在后端 `5684ce3`、Linux amd64、Go 1.26.0 和 SQLite 3.53.0 上，用 10 万首歌及 144,510 条歌单成员关系测量带认证的 HTTP 请求。每轮将一笔 `offset=2670&limit=30` 与五笔 `limit=1` 的请求同时发出，均保留精确总数。五轮中，单连接内存库的首字节最长约 2.78 秒，使用生产连接池上限 10 的本地 WAL 文件库最长约 1.39 秒。
- 复查文件库部署的并发长尾时，保留 WAL 和连接池设置，并分别记录客户端首字节和服务端 `access` 日志的 `dur_ms`。原 NAS 与客户端链路待复测，报告中的 26.7 秒未在本地复现。Seen 1× (2026-12-13)。

### 批量精简接口同时缩减数据库投影

- [songloft-org/songloft#633](https://github.com/songloft-org/songloft/issues/633) 基线 `20a26c5`。Linux amd64 和 Go 1.26.0 上，用 500 首各含 800 KB 插件元数据的合成歌曲验证。逐首查询的 500 个未压缩 HTTP 响应体共 400,228,960 字节，队列模式的 3 个响应体共 115,996 字节。
- 用同一批次比较两种数据库投影，并校验返回的 ID 和响应体大小。先读取完整歌曲再裁剪响应时，后端峰值 RSS 为 270,180 KiB。只查询队列字段和封面、歌词的可用性时，峰值为 132,320 KiB。回归同时核对单曲详情与完整模式的数据一致，以及精简模式的播放、封面和歌词地址。Seen 1× (2026-12-13)。
- 同日复审用 200 首大元数据歌曲验证默认响应。默认改为队列模式后，未压缩响应体从 160,098,564 字节降至 51,272 字节，后端峰值 RSS 从 639,612 KiB 降至 134,976 KiB。精简字段清单也要核对客户端缓存键和可选字段的含义。本次补回 `updated_at`，并验证直链歌曲保留 `bypass_cache: false`，插件音源仍省略该字段。

### 验证游标能在同一个时间戳内定位

- [songloft-org/songloft#632](https://github.com/songloft-org/songloft/issues/632) 基线 `fd85f02`。SQLite 3.49.1 对 `(added_at, id) < (?, ?)` 的执行计划只定位 `added_at`，显式添加双列索引后仍会遍历同一秒内游标之前的行。
- 将同一时间的 ID 范围和不同时间的范围合并分页。项目的 SQLite 3.53.0 在升降序下都通过已有索引定位两段范围，其中同一时间的范围按 `added_at` 和 `rowid` 一起定位。回归覆盖时间相同、删除游标所在行和恰好填满的末页。旧偏移路径在部分筛选计划下会以不同顺序返回同一时间的歌曲，比较两个分页端点的性能时要核对实际返回的 ID。
- 同次复审用 10 万首其他时间且不匹配类型的歌曲验证了另一个边界。SQLite 会在合并结果前尝试读取两段范围，导致同一时间范围已填满一页时仍扫描另一段。先取同一时间的 ID，用剩余名额限制第二段，再读取整页详情。SQLite 3.49.1 上，返回相同 ID 时虚拟机指令数从约 400,400 降至 3,600。
- 在 Linux amd64 上以带认证的 HTTP 请求复测，均跳过总数统计。3,244 首歌、14,451 条歌单成员记录的夹具中，第 3,000 条之后取 30 首的中位数为 17.26 ms（偏移）和 2.23 ms（游标）。10 万首同秒歌曲的夹具中，第 90,000 条之后为 15.47 ms 和 1.97 ms。Seen 1× (2026-12-13)。

### 分开测量分页列表和总数查询

- [songloft-org/songloft#631](https://github.com/songloft-org/songloft/issues/631) 在基线 `36b9e68` 上用 3,244 首歌、14 个自建歌单和 14,451 条歌单成员关系复现了查询开销。SQLite 查询计划显示，列表和计数都从成员表开始，并为每个排除标签重复检查歌单的 JSON。
- 先用 `EXPLAIN QUERY PLAN` 查看两个查询，再分别测量。重写后先匹配歌单标签，再用已有索引按歌单 ID 取成员。Linux amd64 和 Go 1.26.0 上，排除 `hidden,audiobook` 时，三轮基准的中位数从 13.17 ms 降至 1.26 ms（计数），分页接口从 29.34 ms 降至 8.40 ms（`limit=30`）。跳过总数统计的分页也要覆盖刚好填满的末页和越界页，验证两者都返回 `has_more=false`。
- 同次复审用一个没有成员且标签字段为空字符串的歌单复现了列表 500。先检查标签 JSON，再按歌单读取的既有语义将无效值视为空标签。回归验证了默认筛选和精确总数。Seen 1× (2026-12-13)。

### 固定 URL 的音频更新要验证旧缓存命中

- [songloft-org/songloft#629](https://github.com/songloft-org/songloft/issues/629) 在后端基线 `e0a385c` 用 32 秒 M4A 建好原码和 MP3 缓存，保持 URL 与曲目 ID，换成 41 秒 M4A。旧实现继续返回旧文件，即使源站起初声明 `no-store`。
- 同次复审在真实 Chromium 中复现了旧播放 URL 命中浏览器缓存。回归先用默认浏览器缓存策略读到旧音频，再确认开关两次切换均使用新 URL 和新音频。转码回归同时验证首次 HEAD 只探测源站，以及一字节 Range 使用同次播放的稳定产物。Seen 1× (2026-12-11)。 [音乐缓存](docs/pitfalls.md#music-cache)

### 同时审查文档源码和构建产物

- 主仓库基线 `a7edcaa` 的文档站会把带「文档」标签的 GitHub Issue 和评论原样导入。已上线的插件合集出现了第三方平台名称，单查 Git 管理的 Markdown 无法发现这部分内容。
- 在 GitHub 修订参与同步的 Issue 正文和评论，再检查源码、构建后的 HTML、导出 Markdown 和 LLM 索引。Seen 1× (2026-12-08)。[内容来源说明](docs/development.md)

### 用构建后的 HTML 验证文档目录与 API 模型链接

- 本次审查在主仓库基线 `4619c80` 上成功构建文档站，但检查生成的 HTML 发现 RepoWiki 目录使用 GitHub 标题锚点，Swagger 模型生成器使用已关闭的标题属性语法。两类链接均会跳不到对应章节。
- 同时检查站点本身的页面与片段 ID，验证同页目录和跨页模型引用。保留 VitePress 的已有标题 ID，为仓库 Markdown 提供 GitHub 标题别名，生成模型使用显式锚点。Seen 1× (2026-12-08)。
- 同轮审查发现默认语言菜单为 24 个单语页面生成了不存在的对应 URL。根据构建页面清单判断译文是否存在，缺少译文时跳到目标语言首页。197 个构建页面的本地链接检查通过，在 Chrome 的桌面和移动视口实际点击，验证了对应页和首页跳转。

### 曲库冒烟验证使用已写完的音频文件

- 验证安装后的首次扫描时，用复制完成至少 10 秒的音频。测试夹具可以显式把修改时间设得更早，同时检查扫描结果和播放接口。Songloft 会暂时跳过刚修改的文件，以免导入未写完的歌曲。
- 主仓库基线 `6847287` 上验证 AI 安装教程的 Compose 示例时，Linux 上的缓存 dev 镜像 `sha256:618e702a7d01d420774673ad6ee3feb911640d728311e6d1d844ee990f897847` 在首次扫描中跳过了刚生成的 WAV。将夹具的修改时间回拨一分钟再测，同样的只读挂载成功导入并返回 WAV 音频流，重建容器后曲库仍在。
- [songloft-org/songloft#640](https://github.com/songloft-org/songloft/issues/640) 在主仓库基线 `de5fcb0` 的工作树上，用 `TestPluginWriteAudioTagsAndScan` 从真实 QuickJS 桥接写标签并移动超过 10 MiB 的 MP3。将 `scanReadyAt` 改成文件修改时间的隔离对照中，一次增量扫描导入 0 首。按扫描器稳定窗口计算时间并向上取整到 JavaScript 毫秒精度后，同样一次扫描导入目标路径。测试保留真实时间窗口以验证插件拿到的时间可直接使用。Seen 2× (2026-12-08, 2026-12-16)。

### 用真实向导验证插件清单

- 修改脚手架时，用实际向导生成各相关模板，并让 builder 校验生成的清单。核对叠加层输出的字段以及向导自动生成的入口名。
- `plugin-toolchain` 基线 `bded4c3` 实测生成的 Lynx 清单将选中的 `persistent-storage` 覆盖成 `storage`，向导还接受了 builder 拒绝的 `1audit_lynx`。修复后实际生成 Lynx、Vanilla 和 Vue 项目，确认勾选权限进入清单和 ZIP，非法入口名在向导中被拒绝，数字开头的目录名得到有效的默认入口名。Seen 1× (2026-12-08)。

### 对照宿主权限检查验证插件打包

- 权限名以宿主 `AllPermissions` 和实际运行时检查为准。工具链对未知名称记录告警，检查清单格式时仍拒绝非字符串和空权限值。说明通配符覆盖范围时核对宿主的实际匹配行为。
- `plugin-toolchain` 基线 `bded4c3` 的 CLI 拒绝声明 `events` 的插件。修复后，构建和校验都告警并成功，ZIP 保留原清单声明。宿主基线 `f7430af` 的匹配测试确认 `fs.*` 仅匹配 `fs`，访问曲库和外部目录分别需要 `fs:music` 和 `fs:external`。Seen 1× (2026-12-08)。 [Issue](https://github.com/songloft-org/plugin-toolchain/issues/10)

### Termux 发布包要使用 Android 系统 DNS

- [songloft-org/songloft#618](https://github.com/songloft-org/songloft/issues/618) 的日志记录了向 `[::1]:53` 查询设备厂商的账号服务域名 被拒绝。Android 14 模拟器没有 `/etc/resolv.conf`，基线 `a07d8c4` 的静态 Linux 构建通过 JS 插件 `fetch` 复现了同样的错误。
- Termux 使用启用 CGO 的 Android NDK 构建。发布时检查 ARM64 完整版和精简版均链接 Android 的 `linker64` 与 `getaddrinfo`。同一模拟器里的 Android x86_64 构建通过插件访问该账号服务域名得到 HTTP 200，强制使用 Go 解析器后再次复现失败。ARM64 Termux 真机待验。Seen 1× (2026-12-06)。
- 提交 `30bf767` 的首轮发布在 Ubuntu 26.04 runner 上因 `PATH` 找不到 `sdkmanager` 而失败。通过 `$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager` 安装固定版本的 NDK。 [首次发布日志](https://github.com/songloft-org/songloft/actions/runs/47610397701/job/145959199975)
- 同一 Issue 的 12 月 13 日复测日志显示 `version=dev commit=7e19d2f` 和 `platform=linux-arm64`，DNS 查询仍被 `[::1]:53` 拒绝。同一提交的两个 dev Android ARM64 发布文件已核对 SHA-256、Android 动态链接器及 `getaddrinfo`。指导复测时提供 Android 文件直链，并根据新进程的 `platform=android-arm64` 确认使用的构建。 [复测反馈](https://github.com/songloft-org/songloft/issues/618#issuecomment-7661428740)

### Windows 自托管打包要检查依赖下载地址和服务账号权限

- 主仓库 `4740c15` 的 Windows Flutter Bundle 使用自托管主机时，HTTPS 请求 GitHub Release 资产成功，请求 Google Flutter 存储和 `proxy.golang.org` 超时。注册机器前分别探测工具链、包仓库和已固定的 SDK 版本。
- Windows runner 的 `.env` 使用 Flutter 文档列出的 CFUG 镜像和 Goproxy.cn。真机访问 CFUG 索引与 Goproxy.cn 的 Go 模块及校验数据库路径均收到 HTTP 200。Flutter 子模块 `bb16282` 的 MSVC 原生测试通过 3 项。 Seen 1× (2026-12-05)。 [Flutter 镜像说明](https://docs.flutter.dev/community/china)
- 首次验收的 Node 下载较慢，重试前预置同 GitHub 托管构建版本和官方校验值的 Node、Go 缓存。此前共享 FFmpeg 产物约 75 MB，Windows x64 ZIP 约 8 MB。Windows 作业下载该目标的 ZIP 和同一份解析清单。 [GitHub 托管构建](https://github.com/songloft-org/songloft/actions/runs/47486767974/job/145573826534)
- 在 Windows 自托管验收中，FFmpeg 解析器直接拼接 `file://` 和命令行路径，入口条件为假，进程返回 0 且没有生成清单。用 `pathToFileURL` 转换入口路径，并在带空格的路径下测试 CLI。Windows 的 FFmpeg 解包步骤使用 Git Bash 提供的 `unzip`。 [自托管验收记录](https://github.com/songloft-org/songloft/actions/runs/47492128795/attempts/2)
- Flutter 在解析完 Dart 依赖后需要为插件创建符号链接。验收时用 runner 服务账号运行 Dart 并实际创建一个链接。向服务账号 `LOCAL SERVICE` 授予 `SeCreateSymbolicLinkPrivilege` 并重启 runner 后，该测试通过。 [Flutter 依赖失败日志](https://github.com/songloft-org/songloft/actions/runs/47494465138/attempts/1)
- `smtc_windows` 通过 Cargokit 构建 Rust 库。Windows 自托管验收最初只显示 `MSB8066`。在 runner 服务账号下用 CMake 的 `/v:normal` 重放 `smtc_windows_cargokit` 目标，定位到 `rustup not found in PATH`。为 runner 配置独立的 MSVC Rust 工具链，并在同一账号下编译、运行 Rust 程序。 [Windows 打包失败日志](https://github.com/songloft-org/songloft/actions/runs/47494465138/attempts/2)
- 中文 Windows 的 MSVC 按代码页 936 读取无 BOM 的 UTF-8 源码时，`flutter_window.cpp` 触发 `C4819`。给 runner 设置 `CL=/utf-8` 后，用服务账号编译含中文和 emoji 的 C++ 字面量，确认编译结果保留预期码点。 [Windows 编译失败日志](https://github.com/songloft-org/songloft/actions/runs/47494465138/attempts/3) · [MSVC 编码选项](https://learn.microsoft.com/en-us/cpp/build/reference/utf-8-set-source-and-executable-character-sets-to-utf-8?view=msvc-170)
- 主仓库 `a92e5ce` 的 Windows Flutter Bundle 在 `songloft-release-win-x64` 上通过完整构建和三项原生测试，上传的 ZIP 含 Flutter 主程序、Go 后端、WebView 测试程序及 FFmpeg、FFprobe。 [Windows 自托管验收](https://github.com/songloft-org/songloft/actions/runs/47494465138/job/145634764066)

### Windows Bundle 按 Release 尝试轮次核对派发作业

- `7a85fa5` 和 `da3d000` 的 hosted worker 在来源校验时报 `Windows Bundle requires an active main Release`。Actions 作业记录显示出错时派发作业正在运行。旧错误未记录被拒绝的字段，无法确认这两次调用读到的工作流状态。 [首次失败](https://github.com/songloft-org/songloft/actions/runs/47611064583/job/145960621085) · [再次失败](https://github.com/songloft-org/songloft/actions/runs/47616145123/job/145976594651)
- GitHub 可在部分作业已运行时把工作流整体标为 `queued`。按父运行 ID 和尝试轮次读取作业，确认 `Dispatch Flutter Windows Bundle` 仍在运行。继续校验工作流路径、仓库、分支、事件、轮次和后端 SHA，拒绝已结束的父运行。受控 CLI 重放中，旧代码拒绝整体为 `queued` 且派发作业运行中的父 Release，新代码读取构建信息，并拒绝已经结束的派发作业。 [Actions 作业接口](https://docs.github.com/en/rest/actions/workflow-jobs#list-jobs-for-a-workflow-run-attempt)
- 验证基线 `da3d000` 加本地工作树，脚本和测试的哈希清单摘要前 12 位为 `bd5c22d85e85`。Linux x86_64 和 Node 22.17.1 上，`node --test scripts/tests/*.test.mjs` 通过 98 项。GitHub 托管与自托管打包待同一修复提交验收。Seen 1× (2026-12-06)。

### GitHub Pages 应完成正在运行的部署

- Issue 事件相继取消了主仓库 `da0cedb` 和 `f82f1ea` 的 push 部署。`da0cedb` 的最后一轮成功上传了约 19 MB 的站点产物，GitHub Pages 创建部署后返回 `deployment_failed`。服务未提供更具体的失败原因。后续 `f82f1ea` 部署成功，中英文主页都返回 HTTP 200。 [失败运行](https://github.com/songloft-org/songloft/actions/runs/47618157454) · [恢复运行](https://github.com/songloft-org/songloft/actions/runs/47622546678)
- Pages 并发组允许进行中的运行完成，并由 GitHub 保留最新一轮排队任务。部署步骤失败时等待 30 秒，使用同一轮产物重试一次。第二次失败由工作流上报。以 `f82f1ea` 加本地改动验证，工作流和两份说明文件的哈希清单摘要前 12 位为 `2b8cb4ebbbf8`。Linux x86_64、Node 22.17.1 下通过 `actionlint`、本地工作流结构检查和 `npm run docs:build`，构建无 Issue 数据。新配置待远端 CI 验收。Seen 1× (2026-12-06)。 [GitHub Actions 并发说明](https://docs.github.com/en/actions/concepts/workflows-and-actions/concurrency)

### 飞牛原生包使用静态媒体工具

- Songloft 飞牛 FPK 在 `c1dabf7` 工作树验证时，桌面 ARM64 Release 的 FFmpeg 与 FFprobe 要求 `GLIBC_2.38`，x86_64 产物依赖额外的宿主共享库。原生包用同架构的固定 OCI 层摘要取出静态工具，并用 `readelf` 检查 ELF 架构、解释器与动态依赖。
- 本地两种架构的 FPK 均经 `fnpack` 打包成功。Linux x86_64 用解包后的进程验证启停、首次扫描、撤销授权后的记录保留，以及 WAV 转 MP3 与探测。ARM64 运行和飞牛真机验收待执行。Seen 1× (2026-12-05)。 [打包脚本](integrations/fnos/build.py)

### 在成品 FPK 中核对飞牛桌面入口和服务设置

- 基线 `225c684` 的成品 FPK 有两个桌面入口且没有向导表单。给首次设置和日常使用共用一个入口，在安装、升级和应用设置向导中使用相同字段。改变端口时，清单、桌面 URL 和服务监听都读取 `wizard_port`。 [飞牛清单文档](https://developer.fnnas.com/docs/core-concepts/manifest/)
- 新的冒烟检查在旧 FPK 上因第二个入口失败。新版两种架构的成品包均有三份表单和一个桌面入口。Linux x86_64 验证修改账号、密码、端口和旧端口释放，冲突端口保留原进程。用旧包创建歌单后，切换新版生命周期脚本和二进制并读取原库，确认歌单仍可访问。飞牛真机的向导展示、保存和桌面刷新待验。Seen 1× (2026-12-05)。 [冒烟检查](integrations/fnos/smoke.py)

### 自托管 Apple Bundle 要验证 Xcode 与部署目标

- `45ebac1` 的 Flutter Apple Bundle 在自托管 Mac 使用 Flutter 3.44.6 和 Xcode 27.1 时，`lipo -verify_arch` 同时校验两个架构失败，逐一校验都通过。换用 Xcode 26.6 命令行工具的 `lipo` 后，Xcode 27.1 仍因 macOS 10.15 部署目标低于其支持的 12.0 拒绝编译。 [自托管构建](https://github.com/songloft-org/songloft/actions/runs/47382576311/job/145224824336) · [Flutter 上游修复](https://github.com/flutter/flutter/pull/188625)
- 保留当前部署目标时，选择带 Xcode 26.6 的构建环境。同一 SHA 改用 GitHub 托管 `macos-latest` 重跑后，macOS 与 iOS Bundle 均通过。Seen 1× (2026-12-05)。 [托管重跑](https://github.com/songloft-org/songloft/actions/runs/47382576311/job/145242553605)
- 基于 `a02764e` 的本地工作流验证中，Flutter 3.44.8 修复了 `lipo` 校验。用单步 `XCODE_XCCONFIG_FILE` 覆盖 Xcode 工程和 CocoaPods 的部署目标。Xcode 27.1 上重放实际打包步骤后，macOS ZIP 的两个应用架构均声明 12.0，签名检查通过。iOS IPA 的主应用和 Live Activity 分别声明 15.0 与 16.2，内置后端和转码符号检查通过。v2.13.15 的旧 IPA 主应用声明 13.0，工作流仅在 Xcode 27 及以上应用 iOS 覆盖。 [Flutter 3.44.8 更新记录](https://github.com/flutter/flutter/blob/3.44.8/CHANGELOG.md#3448)

### 保存队列要能重试第一次创建请求

- Flutter `328ce50` 和 Lynx `07178b26` 在创建歌单已提交、响应丢失时留下空歌单，同名重试返回 409。客户端在首次发送前保存队列和 `request_id`。后端在同一事务内绑定请求参数和歌单 ID，重试返回原歌单，避免按名称误接其他歌单。
- 用真实后端和本地代理在 201 后断开连接，验证客户端重试复用请求标识并写入原歌单。八个并发创建请求返回同一个 ID。Seen 1× (2026-12-04)。

### 区分电台探测失败和识别为普通音频

- `04ef32b` 在旧 FLV 地址改为 MP3 时保留了旧容器，播放请求返回 502。探测应区分未知结果与已识别的直出音频。前者保留旧结果，后者清除旧容器。
- 在本地后端与真实 FLV、MP3 夹具中，HTML 错误页保留检测记录，随后切换 MP3 并切回「自动」时返回普通播放地址，HTTP 200 返回完整 MP3。Seen 1× (2026-12-04)。

### 用运行时实际选择的 WASM 判断 Lynx 兼容性

- 在 [songloft-org/songloft#616](https://github.com/songloft-org/songloft/issues/616) 中，v2.13.14 预加载了多种 WASM。定位启动问题时，核对运行时选择的解码器、首屏渲染和失败阶段。用 Docker Chrome 121 令 SIMD 探测返回 false 后，发布镜像加载 `legacy-wasm-js.js` 和 `8585c2144c.module.wasm`，主页面显示登录框，智能音箱插件的 HTML 回退页也渲染出内容。飞牛 App 的 iOS 16.3 真机待复测。Seen 1× (2026-12-04)。

### 后端更新检查在版本缺失时要返回失败

- 范围为 [songloft-org/songloft#613](https://github.com/songloft-org/songloft/issues/613)，基线 `b8cb2e43`。上游可返回 HTTP 200 但缺少版本号，空版本可能被比较成「已是最新」。先检查响应大小、JSON 类型与版本字段，再比较版本。检查失败时保留明确的错误响应，让客户端能直接重试。
- 新增的内嵌 Web 清单接口只从固定 Lynx 仓库的正式版或 dev 附件读取。Go 回归通过测试 HTTP 服务验证两个固定路径、缺失附件、非成功状态、无效 JSON 和大小上限。Seen 1× (2026-12-04)。

### 在数据库事务内轮换刷新令牌

- 范围为 [songloft-org/songloft#610](https://github.com/songloft-org/songloft/pull/610)，基线 `128ff41`。条件消费和两次插入共用一个事务，刷新时从已验证的 JWT 延续会话 ID。测试用真实 SQLite 触发器令第二次插入失败，核对旧令牌仍可使用、首次插入已回滚，并在文件库验证两个并发请求中只有一个能成功刷新。临时存储故障返回 5xx，便于客户端保留凭证。Seen 1× (2026-12-04)。
- 同轮审核覆盖了刷新提交后使用旧访问令牌登出的情况。登出先取得写事务，再撤销同会话令牌，提交后失效缓存。旧式共享会话 ID 只在签发记录能够唯一配对时撤销刷新令牌。回归验证另一个登录仍可刷新。

### 对歌单备份同时验收导出和恢复

- 同一 JSON 容量上限用于导入文件和生成的导出文件。导出在临时文件中完成大小检查，再返回下载。两个临时实例用 128 MiB 配置完成 68.01 MiB 文件的导入、导出和恢复，恢复后的内容摘要匹配。64 MiB 配置导入同一文件返回 413。Seen 1× (2026-12-04)。
- 同轮审核用 SQLite 触发器注入第二个歌单的曲目写入失败，确认先前写入的歌单和标签全部回滚。multipart 在结束边界后停止读取，保持正常上传有界。

### 恢复迁移曲库时核对完整相对路径和文件信息

- [songloft-org/songloft#624](https://github.com/songloft-org/songloft/pull/624) 的 `751d466` 在完整路径失配后允许按文件名与近似时长匹配。HTTP 导出和导入回归使用两套 SQLite 曲库，旧实现把不同目录中的同名曲目加入歌单，并写入源曲标签。
- 回退匹配要求目标曲库内完整的相对路径、唯一候选、大小一致和有效时长。证据不足的本地条目计入跳过数。Linux amd64 上的 `TestBackupHTTPMovedLocalSongs` 验证两首正确曲目按顺序恢复并携带标签，无关曲目未被关联，重复导入计数正确。Seen 1× (2026-12-07)。
- 同日复审用两套本地后端扫描了内容不同、大小和时长相同的 WAV。`1c170cf` 把目标的 `Greatest Hits/01.wav` 当成源曲库的 `Artist A/Greatest Hits/01.wav` 并写入其标签。导出时记录已知根目录下的完整相对路径。恢复旧备份时使用原路径，或从明确指定的旧根目录计算相对路径。再跑原反例时只恢复正确曲目，并确认无关曲目没有源标签。

### 批量写入前也要分批查询 ID

- 歌单添加接口在 `6297cdb` 基线的写入路径已分批插入，但校验歌曲时一次给 SQLite 传入所有 ID。`TestAddLargeQueueToPlaylist` 用 32,767 个 ID 走实际 HTTP handler 和内存 SQLite，覆盖超出参数上限以及跨批重复的情况。
- 查询和插入都使用现有的批次大小。查询合并时按 ID 去重，追加仍遵循请求顺序。回归验证了最终成员及其顺序。Seen 1× (2026-12-04)。

### 自定义 HTTP 拨号要保留请求的截止时间

- 范围为 [songloft-org/songloft#609](https://github.com/songloft-org/songloft/issues/609)，基线 `8e76236`。Go 1.26.0 的 `http.Transport` 将连接池拨号与请求取消分离，拨号上下文失去请求的截止时间。移除截止时间传递后，用本地 HTTP 测试复现了拨号收到零值。
- 在受限请求的上下文值中保存截止时间，再由自定义 `DialContext` 恢复，让 DNS 和逐地址拨号使用同一剩余时间。用 `TestPluginNetworkRestrictionKeepsDialDeadline` 走实际 HTTP 传输，检查拨号收到原请求的截止时间。Seen 1× (2026-12-04)。

### 插件运行时加固要验证现有调用行为

- 范围为 [songloft-org/songloft#611](https://github.com/songloft-org/songloft/pull/611)，基线 `dbe9b219`。候选提交 `be668458` 的现有 Go 测试通过。额外回归发现，插件动态路由返回缺少 `Location` 的 302，双栈主机名无法回退到可用的 IPv4 地址，繁忙 VM 的销毁超时则留下了原环境 ID。
- 正确做法是通过插件 HTTP 路由断言普通跳转仍有效，让 TCP 只拨已校验的地址并保留回退，销毁 VM 时唤醒目标环境并在等待期间释放全局注册表锁。查到仓库内插件没有为 `serveFile` 设置续播参数后，保留既有尾部保护。
- 同轮复审补测 WebSocket 的显式默认端口，以及相对缓存目录配合绝对 `cache_path` 的淘汰。比较来源前补齐默认端口，缓存索引统一使用绝对路径。Seen 1× (2026-12-04)。

### 推送主仓库前验证子模块提交可从远端检出

- 主仓库 `6655258` 引用了只存在于本地的 Lynx 提交 `b4b2bac3`。[Release](https://github.com/songloft-org/songloft/actions/runs/46838205746/attempts/1) 和 [Pages](https://github.com/songloft-org/songloft/actions/runs/46838205659/attempts/1) 都在检出子模块时收到 `upload-pack: not our ref`。
- 先将子模块提交推送到其远端，再推送主仓库。在主仓库设置 `git config --local push.recurseSubmodules check`，让普通 `git push` 检查待推送的子模块引用。临时 Git 仓库验证了先拦截、补推后放行。需要核对 CI 所用远端时，从空 Git 仓库直接 fetch 对应 SHA。
- 补推 `b4b2bac3` 后，[Release 的两个 Lynx 检出作业](https://github.com/songloft-org/songloft/actions/runs/46838205746/attempts/2)通过，[Pages](https://github.com/songloft-org/songloft/actions/runs/46838205659/attempts/2)重新部署成功。Seen 1× (2026-12-02)。

### Android APK 构建要复用 Gradle 依赖缓存

- 主仓库 `6655258` 的 [Android Bundle 作业](https://github.com/songloft-org/songloft/actions/runs/46838205746/job/143345378899)解析 Gradle classpath 时，Maven Central 对多项依赖返回 HTTP 429。使用同一 Lynx 提交 `b4b2bac3` 的[独立客户端作业](https://github.com/songloft-org/songloft-player-lynx/actions/runs/46847852029/job/143346297743)恢复了默认分支的 Gradle 依赖缓存，并完成 APK 构建和原生单测。
- 在主仓库 Android 矩阵中同样使用 `gradle/actions/setup-gradle`，减少每次构建重新下载依赖的请求。`138c886` 的[首次构建](https://github.com/songloft-org/songloft/actions/runs/46849806339/job/143366679739)从空缓存开始，完成 APK 上传并保存了 Gradle 依赖。[整轮 Release](https://github.com/songloft-org/songloft/actions/runs/46849806339/attempts/2)在单独重跑因 runner 容量取消的 iOS 作业后通过，已发布的 `version.json` 也指向 `138c886`。
- `b2ed5d7` 的 [Flutter Android Bundle](https://github.com/songloft-org/songloft/actions/runs/47016702684/job/143951952899)已正常加载 Java 17，但两次解析 Gradle classpath 都因 Maven Central 返回 HTTP 429 失败。Flutter 作业也使用 `gradle/actions/setup-gradle`，在清理 Go 编译缓存后、APK 构建前恢复依赖缓存。Flutter Bundle 的远端缓存保存和恢复待验证。
- Flutter `4a2f696` 的[独立 APK 作业](https://github.com/songloft-org/songloft-player-flutter/actions/runs/50694087242/job/156427826028) 在解析 Kotlin 依赖时收到 Maven Central 的 HTTP 429。该作业缺少 Gradle 依赖缓存，现已在 Java 安装后补上 `setup-gradle@v4`。工作流结构校验通过，远端 APK 构建和缓存保存、恢复待验。Seen 3× (2026-12-02、2026-12-03、2026-12-21)。建议把 Gradle 依赖缓存纳入独立 APK 与 Bundle 的共用发布约定。

### 插件商店代理要覆盖默认继承和显式直连

- 范围是插件商店刷新 API，主仓库基线 `9471356`。保存 GitHub 代理后，旧版 API 仍以直连方式处理省略 `github_proxy` 的请求，单源和全部源回归均失败。[songloft-org/songloft-plugin-registry#21](https://github.com/songloft-org/songloft-plugin-registry/pull/21#issuecomment-7336993532)
- 省略字段时读取保存值，显式空字符串走 GitHub 直连，显式非空字符串覆盖设置。用临时 SQLite 和本地 HTTP 夹具断言实际请求目标，同时覆盖私有源携带自身 Token 直连和镜像请求无认证头。Seen 1× (2026-12-02)。

### 文档截图要核对实际布局和图片解码

- 范围：Lynx Web 文档截图，主仓库基线 `32105a6`，Lynx `b4c42b02`。
- 证据：Browserless 的页面初始化把手机视口临时改成 800px。首张首页图虽然是 780 × 1688，仍显示桌面侧栏。FFmpeg 的 WebP muxer 向不可 seek 的 stdout 写入时，还产生了部分 RIFF 长度为 0 的文件，FFprobe 能读尺寸，Pillow 解码失败。
- 做法：通过 CDP 直连无头 Chrome，等 Lynx 的 `data-breakpoint` 与目标视口一致后再截图。FFmpeg 用 `image2pipe` 直接输出编码帧，并逐张解码验证尺寸与内容。
- Seen 1× (2026-12-01)。

### Flutter Windows 依赖校验失败时核对下载结果

- 范围：主仓库 Flutter Windows Bundle，后端提交 `a313ac9`，Flutter 子模块 `169eb67`，Flutter SDK 3.44.6。
- [失败作业](https://github.com/songloft-org/songloft/actions/runs/46591178105/job/142450637710)的 Go 编译与 3 项 WebView 测试通过。`media_kit_libs_windows_video` 1.0.11 在 CMake 配置时下载 `ANGLE.7z`，随后报告 MD5 校验失败。上游 CMake 没有读取下载状态。本地用同一函数校验未完整下载的文件，得到相同错误。通过 GitHub Releases API 取得完整的 v1.0.1 文件后，原函数替换了损坏副本并通过校验。
- 排查时核对固定下载地址、下载状态和文件摘要，再对照使用相同工作流、Flutter 子模块与 SDK 的构建。[此前作业](https://github.com/songloft-org/songloft/actions/runs/46567047355/job/142370050981)和 [`32105a6` 的作业](https://github.com/songloft-org/songloft/actions/runs/46591882757/job/142457462692)均上传了 Windows ZIP。保留摘要校验，原失败作业的下载状态未知。
- Seen 1× (2026-12-01)。

### Docker 版本排查要检查实际运行的二进制

- 范围：[songloft-org/songloft#603](https://github.com/songloft-org/songloft/issues/603)，发布镜像 `v2.13.13`（`57a9f6b`），修复工作树基于 `1b802a5`。
- 证据：Docker 实际执行 `/app/data/songloft`。旧入口脚本把 `v2.13.13` 的主版本解析为 0，保留了无前缀的 `2.8.2`。Linux amd64 Docker 使用发布镜像与按报告版本信息重建的旧后端复现，并确认修复后 HTTP 与实际进程的 CLI 版本、Git 提交和构建时间一致。
- 规则：排查时分别检查镜像底包、数据卷可执行文件和 HTTP 返回值。正式版逐段排序前统一去掉可选的 `v` 前缀，回归同时覆盖替换旧版本、保留同版本和保留更高版本。
- Seen 1× (2026-11-30)。

### 目录整理要区分请求与预览响应的路径基准

- 范围：目录整理 API 和插件调用方。报告者在 `v2.13.13` 恢复运行后确认相对路径的预览与执行均成功，并报告插件执行前需转换预览路径。[songloft-org/songloft#602](https://github.com/songloft-org/songloft/issues/602#issuecomment-7300540337)
- 规则：预览响应的 `new_path` 已包含曲库根目录。执行时沿用预览请求中的 `target_path`，如 `Artist/Album/Track.flac`。[歌曲 API](docs/repowiki/API%20接口参考/歌曲%20API.md#5-文件整理)
- Seen 1× (2026-12-01)。

### 审查同一文件的所有标签写回入口

- 范围：[songloft-org/songloft#596](https://github.com/songloft-org/songloft/issues/596)，主仓库基线 `3b800e4`，标签库基线 `146a98e`。
- 证据：标题、歌词与封面编辑在遗漏的格式上沿用整块重写。自定义标签同步在 MP3、FLAC 和 M4A 上也绕过增量写入。空对象另外承载歌曲详情页的主动同步操作。
- 规则与验证：逐入口提交目标字段，由容器写入器判断能否安全回写。HTTP 回归让库中的艺术家和年份与文件不同，证明改标题、歌词及同步自定义标签时保留文件原值，同时覆盖主动同步与共享 CUE 文件保护。
- Seen 1× (2026-11-25)。

### 用实际宿主接口判断开发版插件兼容性

- 曲库刮削插件此前探测单个写入方法，缺失时显示固定的最低版本。两个后端都可上报 `dev`，实际具备的接口取决于各自的构建源码。
- 插件 `16807dd` 检查所需方法并报告缺失项。同一个 [CI 产物](https://github.com/songloft-org/songloft-plugin-music-scraper/actions/runs/45127785371) 在 `9812394` 和基于它且包含刮削接口的工作树上实测。两者均上报 `dev`，前者返回六个缺失方法，后者成功读取目录。
- Seen 1× (2026-11-23)。

### 通过实际插件路由验证 JSON 请求体

- 范围是曲库刮削的 Lynx 插件 `onHTTPRequest`，主仓库工作树基于 `9812394`。
- Linux Docker Chrome 在 Web 回退页成功读取目录，但点击「开始刮削」返回「无效的请求数据」。宿主桥传入 UTF-8 字符串，SDK 类型写的是 `Uint8Array | null`，直接使用 `TextDecoder` 导致解析失败。
- 按运行时契约解析 `String(req.body ?? '')`。重新上传 ZIP 后，Chrome 320、600、960、1440 逻辑像素下的目录与预设交互通过。真实插件 POST 启动任务，刷新接回进度，确认一首歧义曲目后查询到两首已写入。
- Seen 1× (2026-11-23)。

### SCAN-FORMAT-001：新增扫描格式要验证默认播放地址

- 本地 DTS 支持的主仓库基线为 `01284955a6e1272b2dfb0fb03b2dcadca5f2c831`。[songloft-org/songloft#588](https://github.com/songloft-org/songloft/issues/588)
- 隔离移除迁移时，真实 DTS 夹具扫描发现零首。仅恢复旧播放逻辑时，已入库歌曲的默认地址返回裸 DTS。现有 Docker 镜像的 ffprobe 无法读取同一个样本。
- 迁移与扫描回退列表同步新增扩展名，复用 ffprobe 补齐技术参数，默认播放走已有兼容转码。扫描迁移测试用 `UpTo` 验证目标版本，避免之后的格式迁移改变预期值。Docker 和 Bundle 的精简工具同时启用对应 demuxer。
- 本地 `.dts` 和 `.DTS` 都完成入库，5.1 输入默认返回双声道 MP3，显式 FLAC 保留六声道，Range 与 HEAD 通过。Linux FFmpeg 8.0.1 候选工具通过了 DTS 和 DTS-HD 的实际后端扫描与播放。Docker Chrome 在曲库点播后确认默认请求返回 MP3，播放进度持续推进。
- Seen 1× (2026-11-21)。

### CI：签名配置变更需要启动新一轮发布

- [后端 Release](https://github.com/songloft-org/songloft/actions/runs/44754365874)生成了 Bundle 测试包，缺少 Lynx 桌面与 Android 发布签名时跳过 `Create Release`。随后补齐 Secrets，文档 push 只触发文档站。
- 改签名配置后从对应仓库手动运行工作流，检查实际发布 job 与目标 Release 附件。签名身份和触发规则见 [Bundle 发布指南](docs/bundle-mode.md#发布触发与签名)。
- 补齐签名后的[首轮构建](https://github.com/songloft-org/songloft/actions/runs/44830577454)在 Android Gradle 解析依赖时收到 Maven Central 的 `429`。[下一轮后端 CI](https://github.com/songloft-org/songloft/actions/runs/44832013772)在相同签名配置下通过，发布了 Bundle 安装包和签名清单。
- Seen 1× (2026-11-21)。

### BUNDLE-FFMPEG-001：多平台资产必须绑定具体 Release 身份

- 范围：后端 Release 的 Flutter/Lynx Bundle 构建与 `tools/ffmpeg-builder` 资产解析。
- 规则：构建开始时按 `dev` 或稳定通道解析具体 Release tag，校验 manifest 的源码提交、平台、ABI、大小和 SHA-256，并把 `ffmpeg-resolution.json` 交给所有矩阵 job。不要在单个平台 job 直接下载滚动 `latest` 文件。
- 正确示例：解析记录同时保存 `release_tag`、`source_commit`、`manifest_sha256` 和资产摘要；重试只复用记录中的固定 URL 与摘要。
- Seen 1× (2026-11-20)。[FFmpeg dev CI](https://github.com/hanxi/ffmpeg-builder/actions/runs/44751699585) 发布了十个平台资产。[后端 CI](https://github.com/songloft-org/songloft/actions/runs/44754365874) 校验了同一份清单，并生成了 Lynx Android、iOS、Windows 和两种 macOS 架构的安装包。真机安装与播放待验收。

### BUNDLE-FFMPEG-002：原生转码应保留拉流选项中的空值

- 范围：iOS Bundle 的 FFmpeg 原生运行器及电台、HLS 回环网关。
- 证据：在主仓库基线 `c6eb437` 的工作树中，Linux 下的 `TestHLSTranscodeRealFFmpeg` 在原生运行器使用字符串解析 FFmpeg 参数时失败。HLS 网关传入了空的 `http_proxy`。改为直接设置 `AVDictionary` 后，实际 TS、HLS 和 AES-128 HLS 转码及取消回归通过。
- 正确示例：用 `av_dict_set` 传递原值，包括空代理和以 CRLF 结束的 HTTP 请求头，同时保留输入协议及格式白名单。
- Seen 1× (2026-11-20)。状态：Linux 原生分支已验证。iOS 真机待验收。

### BUNDLE-FFMPEG-003：原生桥接需编译验证发布使用的 FFmpeg 头文件

- 范围：iOS Bundle 原生桥接与后端 Linux 质量检查。
- 证据：`b786eca` 在本地 FFmpeg 5.1 编译通过，Release CI `44745510791` 的较新 FFmpeg 头文件已删除 `FF_PROFILE_AAC_LOW`。
- 规则：优先使用 `AV_PROFILE_AAC_LOW`，旧版头文件通过条件定义兼容。保留 CI 原生测试，覆盖本机与发布环境之间的 FFmpeg 版本差异。
- Seen 1× (2026-11-20)。

### BUNDLE-PORT-001：动态端口必须在监听后同步到所有 URL 生成器

- 范围：Bundle 移动后端、JS 插件宿主地址和内部插件代理 URL；[songloft-org/songloft-player-lynx#16](https://github.com/songloft-org/songloft-player-lynx/issues/16)，父仓库基线 `dff636c`，Lynx 基线 `c403ea0`。
- 失败证据：报告日志显示后端以请求端口 `0` 初始化，实际 listener 使用 `33807`，但音箱插件的宿主桥仍生成 `localhost:0`。同一日志中的普通本地播放使用实际的 `127.0.0.1/play`，说明问题集中在启动前捕获端口的 URL 生成器。
- 规则与修复：`net.Listen` 返回后，将真实端口同步到 `InternalURLResolver`、JS 插件管理器及已存在的桥接处理器，再开始接受请求。Bundle 的动态端口不能只写入配置或返回给客户端，任何缓存监听端口的地址生成器都必须更新。
- 验证：新增解析器端口更新、管理器更新既有桥接处理器、宿主地址及移动 listener 入口回归；`make check` 与 `go test ./internal/app ./internal/services ./internal/jsplugin ./mobile` 通过。Lynx Android 真机和音箱复测待用户环境验收。
- Seen 1× (2026-11-20)。状态：父仓库本地未提交修复。

### JSPLUG-003：插件宿主基础 URL 需要携带部署路径

- 范围：JS 插件宿主桥接，[songloft-org/songloft-plugin-miot#149](https://github.com/songloft-org/songloft-plugin-miot/issues/149)，后端修复基线 `4e90470`。
- 证据：Linux amd64 上，Songloft v2.13.12（`8c014b3`）与 智能音箱插件 v2026.11.20.1 在 `/songloft` 部署下，浏览器打开及刷新智能音箱页均触发未带部署路径的 `/api/v1/songs/stats` 并返回 404。
- 正确示例：将路由使用的 `BasePath` 传入桥接处理器。`getHostUrl()` 和 `getNetworkAddresses()` 使用同一个基础 URL 构造函数，使插件能直接追加 `/api/v1/…`。回归同时覆盖根路径、单级及多级子路径和动态监听端口。
- 验证：旧实现未通过两组子路径回归，修复后 `make check`、定向 race 检查、三种路径的实际插件 HTTP 请求均通过。Docker Chrome 首次打开及刷新时均成功显示歌单控件，插件响应包含「全部歌曲」。真实音箱播放待验收。
- Seen 1× (2026-11-20)。状态：后端本地未提交修复。

### PLAY-STREAM-001：音箱播放流必须登记并按会话切换回收

- 范围：本地歌曲播放、播放活动会话和鉴权 context；[songloft-org/songloft#584](https://github.com/songloft-org/songloft/issues/584)，基线 `7dede0c`。
- 失败证据：报告日志中的同一歌曲连续出现多个 `/songs/{id}/play` 请求，部分请求保持数十秒到 19 分钟，已传字节远少于声明长度。旧实现的本地 `http.ServeFile` 不登记播放活动，且鉴权写入的 typed `client_id` key 与播放活动读取的 string key 不相等，生产请求无法按客户端会话取消旧流。
- 规则与修复：认证中间件和播放活动共用同一个 typed context key；正式播放登记 `CatPlay`，同会话切换歌曲时回收旧播放流；本地及缓存文件通过可观察 context 的 `ServeContent` 保留 Range/条件请求语义，并在下一次读写前结束已取消的流。同曲请求继续保留，以兼容同一客户端向多台音箱同步播放；预热和转码条目不受影响。
- 验证：基线隔离副本运行新增鉴权和本地流回收回归均失败，修复后通过。`make check`、定向播放/鉴权/播放活动测试、`CGO_ENABLED=1 go test -race ./internal/services/playactivity ./internal/middleware ./internal/handlers -run 'TestGetSongPlay'` 通过。完整真实音箱发声、外接机械硬盘吞吐和 Docker 部署未验收。
- 边界：完整 `go test -race` 运行在既有 `TestPlaylistCoverRemoteTimeoutStillServesLocalMember` 并行子测试中报告 goose 全局 `SetBaseFS` / `SetDialect` 数据竞争，日志见 `/tmp/songloft-584-race-full.log`，与本次播放代码无调用关系。
- Seen 1× (2026-11-19)。状态：本地未提交实现，Issue 报告人的设备环境仍待复测。

### BUNDLE-ANDROID-001：在应用沙盒内验证内嵌 SQLite

- 范围：Flutter 与 Lynx 的 Android x86_64 Bundle。比对后端提交 `8c014b342ea69683293fec729e9396a925b94e66` 和 `81204e279428db3565f4c33df176a76f7fbf4514`，两包的 modernc SQLite 和 libc 版本一致。
- 证据：在同一个 Android 14 x86_64 模拟器上，将 Flutter 2.13.12 公开 APK 和 Lynx 候选 APK 的 Go 库分别放入同样的应用测试宿主。两者在启动后端时均因旧 Linux `lstat` 被沙盒终止。使用 Android NDK 的 SQLite 驱动的候选库在同一宿主返回健康检查 200。证据见 `/tmp/songloft-bundle-build.v9dPHY/sqlite-android-harness/{results,crashes}.log`。
- 规则：把修复限定在验证过的 Android x86_64 gomobile 路径，复用既有 SQLite 文件、迁移与排序函数。附带记录其他架构选择的驱动。APK 构建通过与实际启动分别验证，完整界面仍需设备验收。
- Seen 1× (2026-11-18)。

### RADIO-001：电台入口的 URL 后缀可能与实际媒体容器不同

- 范围：[songloft-org/songloft#578](https://github.com/songloft-org/songloft/issues/578)，电台播放 URL 与服务端音轨提取，基线 `81204e279428db3565f4c33df176a76f7fbf4514`。
- 证据：数字路径的直播地址经两次重定向返回 HLS 主播放列表，媒体分片含 HEVC 与 AAC。基线的 HTTP 添加响应给出 `/play`，客户端据此选择渐进式播放。新实现的 HLS 模式给出 `/play.m3u8`，经实际代理取得的分片可解码 HEVC 帧，同一电台改为仅音频后输出单轨 MP3。日志在 `/tmp/songloft-578.jCp7cj/{baseline,live}.log`。
- 规则与示例：在电台数据中保存用户声明的播放模式，原始入口地址保留重定向行为。向客户端输出与最终响应类型一致的播放路径。音频提取复用有地址校验的[直播拉流网关](docs/pitfalls.md#hls-proxy)。
- Seen 1× (2026-11-18)。

### RADIO-002：按客户端播放能力启动直播转封装

- 范围：[songloft-org/songloft#579](https://github.com/songloft-org/songloft/issues/579)，后端基线 `3184a8b745a4e834c4607ba34bc13caa45601aee`，Lynx 基线 `debad6e80f422c9ed092fa3a5e4af21d34426a83`。
- 证据：本地 FLV 在旧 FFmpeg 白名单下以零输出拒绝，放行后产生单轨 MP3。虎牙报告源用现有电台 UA 经实际后端得到原始 FLV、H.264 + AAC 的 HLS 分片和单轨 MP3。日志见 `/tmp/songloft-579-verify.IUctyN/actual-source.log`。
- 规则与示例：保存源封装并返回明确的播放路径。仅由正在播放且需要兼容输出的客户端创建 HLS 会话，播放取消时回收，普通断流保留原路径重试。浏览器直放时同一个媒体元素负责普通播放和全屏，验证同时检查播放时间、解码帧数及上游请求次数。
- 后续路径校验回归（基线 `00162dd`）：HTTP-FLV 电台通过 `/play.m3u8` 的 GET／HEAD 均返回 200，且错误的带后缀路径会取消原有播放。两个后缀都在联系上游或激活播放会话前校验电台模式，验证同时检查 404、上游请求次数和原播放上下文。 [#579 后续报告](https://github.com/songloft-org/songloft/issues/579#issuecomment-7082650501)
- 自动模式的探测必须在给播放器发地址之前完成。用无后缀 FLV 及经 `.php` 跳转的 HLS 夹具验证添加、换源和显式切回自动模式均生成正确的后缀。手选模式和探测结果分开保存，旧源的探测结果不能回写到新源。
- 批量切回自动的复测（2026-12-04，`9438eb04`）：十条各延迟约 1.65 秒的源逐台均成功，旧的整批 3 秒预算只识别四条。每条从取得并发名额时计时，客户端按批量大小设置超时。保留同一地址上次的识别结果时，也要更新 SQLite 触发器。候选后端通过实际 HTTP 请求识别了十条受控源和 Issue 中的四条公开源。
- 同轮审核：三个八台批次共用探测名额时，旧流程全部超时，每批只识别四台，模式已全部写入。先探测，再同事务保存模式和识别结果，提交前核对电台快照。只接纳一个需要探测的批次。复测一批完成，另两批快速返回 503 且保留原数据。定向回归同时覆盖请求取消和探测期间手动修改。
- Seen 1× (2026-11-19)。

### RADIO-003：FLV 直播续流要重新访问电台入口

- 范围：[songloft-org/songloft#579 后续日志](https://github.com/songloft-org/songloft/issues/579#issuecomment-7056482402)，后端基线 `47458a95dae6f8e5560814c6c71dc4267bea62f8`。
- 证据：附件含一条约 123 秒的播放请求。两条报告中的虎牙源在本地旧版分别于约 128 秒、131 秒结束。受控 FLV 夹具中，旧实现结束响应时只访问了一次重定向入口。
- 做法：正常 EOF 后，在同一 MP3 响应内重新访问保存的电台入口以取得新的重定向；首帧前按帧速率补有限的静音。受控回归校验第二次访问入口、MP3 拼接后可解码、固定长度源正常结束，以及显式 MP3 路径只带查询 token 即可播放。
- 验证：两条虎牙源分别通过 `/play` 和 `/play.mp3` 播满 155 秒，同一响应的最大收包间隔约 0.30 秒。Docker Chrome 播放 6 秒后结束的夹具，跨两次回源推进至 9.19 秒，只收到一条播放响应，起播后无 `waiting` 事件。
- 同次续流优化：报告人在一条 362 秒的响应内测得 2.88 秒和 2.02 秒的补齐静音。本地以 `bcbd41c` 为基线，用网关和 FFmpeg 追踪两条虎牙源，上游 EOF 到原编码结束还有约 5–6 秒的缓冲输出。网关在 EOF 时就重新访问入口，下一轮接手已经准备的连接。各拉流 155 秒，观察到的静音从 2.016 秒、1.728 秒降至 0.576 秒、0.288 秒。回归验证新连接仅接手一次，预拉失败可正常重试，取消会释放未用连接。L17A 上的优化效果待复测。 [报告人的长播实测](https://github.com/songloft-org/songloft/issues/579#issuecomment-7062955987)
- 后续取证（基线 `00162dd`）：Linux amd64 通过实际 `StreamAudio` 和 FFmpeg 对两条公开虎牙源各取流 385 秒，每条跨 3 次上游重开。分别观察到 48 帧和 36 帧的最长补帧段（1.152 秒、0.864 秒），4.03 秒未复现。补帧时长和 HTTP 字节到达间隔需分别测量。本轮仅从 HTTP 客户端收流，未对音箱推送。 [真机及服务端复测报告](https://github.com/songloft-org/songloft/issues/579#issuecomment-7082650501)
- Seen 1× (2026-11-21)。

### LYNX-CACHE-001：回退页必须直接引用带版本的宿主脚本

- 范围：Electron 与系统 WebView 的 Lynx 插件回退页，[songloft-org/songloft-plugin-miot#143](https://github.com/songloft-org/songloft-plugin-miot/issues/143)，服务端基线 `b6719811adbf56737ec08f45ec2bcfb636aa209a`。
- 证据：[桌面修复](https://github.com/songloft-org/songloft-desktop/commit/502688952fe0198d9e78dc7acc2c6716f9dde9d2) 记录旧的无版本 shim 曾被缓存一年，且旧脚本不会设置 Lynx bundle 地址。隔离旧 Go 路由后，回归用例因回退页仍使用固定地址而失败。
- 规则与正确示例：在服务回退 HTML 时直接改写工具链生成的 shim 引用，按嵌入内容版本化 shim 和桥接模块。插件生成自己的 bundle URL，宿主读取声明即可。浏览器尚有旧的不可变缓存时，单独更改旧 URL 的响应头无法使浏览器请求该 URL。
- 验证：Docker Chrome 先命中旧 shim 的不可变缓存夹具，再打开子路径部署的 正式版智能音箱插件，三个新资源和插件 API 均返回 200。证据位于 `/tmp/songloft-lynx-cache-1yoKQ2/`。Electron 应用和原生 Lynx frame 未实测。
- Seen 1× (2026-11-18)。

### SCAN-EXCLUDE-001：排除扫描与排除自动歌单要分开解释

- 范围：定向扫描、排除诊断及客户端扫描入口；songloft-org/songloft#573，基线 `4e73b078d86472e0c3409d24a87a6aca2b82380a`。
- 证据：报告人确认将 `yt-dlp` 加入扫描排除是为了避免单曲目录生成大量歌单；子目录定向扫描继承该规则，旧接口返回成功启动，最终没有发现歌曲。隔离移除启动校验后，新回归观察到 200 和后台任务；移除遍历诊断后，实际剪枝目录没有记录。
- 规则与 Done right：复用扫描匹配器返回路径和命中规则；全排除不启动，混合目录正常扫描并解释跳过项。诊断只数被剪枝目录，不能为估算歌曲数额外遍历。保留排除及清理语义，不增加临时豁免；只排除自动歌单用现有 `auto_create_exclude_dirs`。真实 HTTP、客户端正反向测试与验证边界见[记录](docs/issue-573-scan-exclusions.md)。
- Seen 1× (2026-11-17)。状态：本地实现与验证完成，用户随后授权提交、推送与 Issue 回复，具体交付以本批记录为准；不把本地夹具当成报告人 Docker 验收。

### HTTP-PROXY-001：插件的独立 Transport 必须显式接入全局代理

- 范围：QuickJS `fetch`、`songloft.net.httpStream` 与公共代理契约；[songloft-org/songloft#575](https://github.com/songloft-org/songloft/issues/575)，基线 `8177b2f208d8436f24a97e08a4ae237f372f88c5`。
- 证据：设置端点已保存代理，运行时普通及跳过 TLS 校验的 Transport 却没有 `Proxy`；旧实现下四组请求回归失败且代理命中为 0，回环直连对照通过。仅检查代理配置保存或插件商店客户端不能证明插件 `fetch` 已接入。
- 规则与 Done right：两种独立 TLS 连接池都按请求调用 `httputil.ProxyFromGlobal`；保留重定向、权限和回环语义。已有 JS 环境切换 / 清空代理回归及 race 检查通过；正式 lyrics 插件的精确 / 模糊搜索经真实 CONNECT 隧道取得夹具歌词，本地自定义源仍直连。完整记录见[验证记录](docs/issue-575-verification.md)。
- Seen 1× (2026-11-17)。状态：本地修复与验证完成；提交、推送及 dev 构建状态见本次交付记录。报告人的 Docker、mihomo 和线上 LRCLIB 未验收。

### HTTP-PROXY-002：用独立进程验证代理环境变量回退

- 范围：插件后端 HTTP 请求，[songloft-org/songloft#575 后续报告](https://github.com/songloft-org/songloft/issues/575#issuecomment-7095407548)，基线 `0ed7f396be4851081ffd35f6b3e7b8bdcee01ee4`。
- 证据：报告人确认网页配置生效。旧实现的独立进程回归中，HTTP 和 HTTPS 环境代理均零命中。新增回退后，Docker host 网络中的正式歌词插件通过环境变量配置的 CONNECT 代理完成精确和模糊搜索，保存代理后即时切换，清空后恢复环境变量回退。
- 规则：Go 首次使用 `http.ProxyFromEnvironment` 时缓存进程环境。用独立进程设置变量并验证协议、`NO_PROXY` 及应用设置优先级，避免测试读取宿主代理或受执行顺序影响。
- Seen 1× (2026-11-23)。

### SCAN-ORDER-001：自动歌单空更新也会经触发器改变排序

- 范围：自动歌单重建与默认列表排序；[songloft-org/songloft#573](https://github.com/songloft-org/songloft/issues/573)，基线 `8177b2f208d8436f24a97e08a4ae237f372f88c5`。
- 证据：真实内存 SQLite 中，恢复旧生成查询后，两项回归分别暴露相同 position 的旧歌单因更新时间改变而重排、新自动歌单因默认 position=0 插到手动歌单之前。只删除 UPDATE 中显式的时间赋值仍会触发数据库更新时间，不能解决空写问题。
- 规则与 Done right：元数据无变化时不执行 UPDATE；新增自动歌单与普通歌单一样在事务内追加位置。验证同时覆盖历史同位置数据和新增目录，并确认成员/真实封面变化仍更新、用户位置及置顶偏好保留。
- 验证：最终排序回归在旧查询 overlay 下两项按预期失败，新实现全量 `make check`、自动歌单测试及真实文件搬移/定向扫描/手工添加 HTTP 场景通过；详见[验证记录](docs/issue-573-verification.md)。歌曲不可见的原始报告尚未复现，不能把排序修复当作整个 Issue 已解决。
- Seen 1× (2026-11-17)。状态：排序部分修复与本地验证完成；提交、CI 及版本可用性以 #573 后续回复为准。

### LICENSE-001：跨仓库许可证核对要覆盖正文、包元数据与分发副本

- 范围：主题、插件、工具链及客户端声明；主仓库基线 `44309463af527e5aff5273ef7abc74d820b8a6d3`。
- 证据：2026-11-17 的本地 21 仓库检查发现八个子仓库缺少根 LICENSE；Subsonic README 写 MIT，而 `plugin.json` 自初始提交即声明 Apache-2.0；工具链七个包自创建即声明 MIT，不能仅凭根 README 不同就判为遗漏。
- 规则与 Done right：沿实际资源/包路径核对声明和正文；已声明 Apache-2.0 的仓库补同一标准正文，npm 包按自身元数据放置 LICENSE，并用 `npm pack --dry-run --json --ignore-scripts` 检查实际收录。工具链 README 明确七个 MIT 例外，保留第三方许可证；脚手架基础模板也带 LICENSE。
- 验证：八个根 LICENSE 与主仓库正文逐字节一致，12 个工具链 npm 包均收录匹配正文；本地证据、工作树标识与相关 Not run 见 `/tmp/songloft-license-fix-20261117/verification.json`，提交 SHA、推送及自动流水线结果另见同目录 `delivery.json`。
- Seen 1× (2026-11-17)。状态：本地修正完成，按本批授权提交、推送并核对自动流水线。

### LYNX-FALLBACK-001：WebView 回退路由必须连接实际分发的运行时

- 范围：Flutter 打开 Lynx 插件的公共 HTML 回退，主仓库基线 `39cc87db2a1b92f0be2d96741dc3a1178a1ea7c3`，Flutter 基线 `7fc5a04e4c65dfe54b0df299671bbecd2b4f8478`。
- 证据：现有 Docker 的 `/api/v1/jsplugin-assets/web-core/static/js/client.js` 返回 404，而内嵌 `/web-core/static/js/client.js` 返回 200；旧路由只查独立磁盘目录。Android 14/API 34 x86_64、系统 WebView 113.0.5672.136 的隔离回退页复现白屏，`lynx-view` 未定义；复用内嵌资源后，miot 2026.11.16.2 正式包显示设备、歌单和设置入口并发起业务 API 请求。
- 规则与 Done right：在应用装配时向插件管理器注入内嵌 web-core FS，插件公共路由直接提供 JS/CSS/WASM；保留磁盘整套覆盖，不混用不同版本文件。固定名称文件使用 `no-cache`，不能因运行时升级仍缓存一年。开发环境手工放过 web-core 的成功不能代表正式镜像可用。
- 验证：`make check`、Swagger 生成、资源/路径/MIME 回归通过；隔离恢复仅磁盘读取时四项资源用例均因 404 失败，安卓页面同时恢复白屏。证据 `/tmp/songloft-flutter-lynx-20261117/`：`check.log`、`assets-before.log`、`webview-{before,inspect-final}.log`、`before-webview.png`、`android-webview.png`；最终工作树标识见 `worktree-final.json`。
- 边界：系统 WebView 截图来自最小 Android 宿主，ADB 实际点击可进入设置（`android-settings.png`）。完整 Flutter debug 构建在 Gradle 依赖解析期间主动停止，未产出 APK（`flutter-debug-build.log`）；完整 Flutter 包交互、真实手机、音箱发声、iOS/macOS/Windows 为 Not run。lite 或旧 Flutter 嵌入构建仍需独立 web-core 目录。未替换用户 Docker；提交、推送与同 SHA CI 另行核对，正式版本及部署另行验收。
- Seen 1× (2026-11-17)。状态：服务端修复及系统 WebView 对照验证完成。

### CI-004：Flutter Linux 发布必须固定构建系统基线

- 范围：标准 Flutter Linux 与后端 Linux Bundle；主仓库基线 `3db91f69c1c00eecf04f630ba425df91c6fb5544`，Flutter `cebc894cde359a0d366c23d9a3acc75ade7832f2`。
- 证据：[失败 Linux job](https://github.com/songloft-org/songloft/actions/runs/43882625312/job/133353770838) 的 `ubuntu-latest` 已切换到 Ubuntu 26.04，安装 `libayatana-appindicator3-dev 0.5.94-1build1` 后，`tray_manager_plugin.cc:118` 的 `app_indicator_new` 因 `-Werror,-Wdeprecated-declarations` 编译失败。此前成功发布使用 Ubuntu 24.04。
- 规则与 Done right：两个 Linux 发布 job 同时固定 `ubuntu-24.04`，保留现有编译告警策略和发行版兼容基线；不能只修标准版而让 Bundle 继续跟随 latest 漂移。本次仅修改 runner 选择。
- 验证：actionlint v1.7.12 检查两个工作流通过；原始日志 `/tmp/songloft-release-2.13.11-20261116/linux-baseline.log`。正式版本的实际 Linux 构建另行验收；Not run：桌面安装和托盘交互，运行时代码未修改。
- 远端验收：`v2.13.11` 的 [Flutter Linux job](https://github.com/songloft-org/songloft-player-flutter/actions/runs/43887627188/job/133369948089)（源码 `7fc5a04`）与 [Linux Bundle job](https://github.com/songloft-org/songloft/actions/runs/43892661200/job/133389054723)（源码 `da5d0da`）均实际使用 Ubuntu 24.04 并成功构建；标准版 tar.gz/DEB/RPM/AppImage 四项产物齐全。两端完整正式发布 CI 通过，版本、提交标识及资产清单回读正确；日志 `/tmp/songloft-release-2.13.11-20261116/{flutter,backend}-linux-fixed.log`。
- Seen 1× (2026-11-16)。状态：固定基线的实际构建及正式版本发布已验收；桌面实际安装和托盘交互仍 Not run。

### LYNX-FOCUS-001：scroll-view 委托焦点会改变长表单点击目标

- 范围：公共 Lynx HTML 回退与 Lynx Web 嵌套插件，基线 `e2bfea9b1b2ccce65176f27e9fa0968dbc14acd9` 加工作树。
- 证据：真实浏览器 pointerdown 命中高级设置后，scroll-view 的 delegatesFocus 将焦点转移到首个密码框，滚动归零，mouseup/click 变成祖先；仅等待或修业务 blur 无效。去除宿主 guard 的隔离反向检查使新增用例失败。
- 规则与 Done right：宿主对非文本控件的鼠标按下阻止默认委托焦点，并 blur 当前输入；保留输入路径本身的默认编辑行为。服务端 shim 与客户端同名副本同步，实际嵌套 frame 和回退均操作长表单。证据见 miot `docs/lynx-migration.md`；3 项 shim 回归通过，原生触摸验收仍是 Not run。
- 同日封面复核：用户 Docker 的旧桥接没有 resourceUrl；相同实际歌单 30 行封面全部为空。新增宿主能力后按授权提交主程序，保留图片直接请求，避免插件后端 Base64 兼容造成额外开销。UI 和插件源码更新不能替代宿主更新，验证必须记录实际运行的宿主版本。
- Seen 1× (2026-11-16)。本轮按用户明确授权提交主程序；发布和设备边界见交付记录。

### ALBUM-001：专辑顺序必须在分页前统一解释音轨与碟号

- 范围：专辑列表、ID 队列、扫描及标签契约；songloft-org/songloft#571，基线 `7180df38176ca7b44c1a7d8cf2b3ec269d35ac7d`。
- 证据：原 HTTP 默认添加时间，Lynx 还显式请求该排序；保存轨号不等于使用轨号排序。恢复旧排序机制后，数字 1/2/10、多碟、分页与 ID 列表回归均失败。
- 规则与 Done right：完整歌曲与 ID 查询在 LIMIT/OFFSET 前共用数字碟号/轨号排序；核对客户端显式参数和后台补齐队列。迁移只加字段，既有碟号须通过重新导入读取；标签写回保留旧调用者没有提供的碟号。真实 SQLite、六格式标签、扫描/重扫、浏览器列表及播放队列证据见[验证记录](docs/issue-571-verification.md)。
- Seen 1× (2026-11-16)。状态：实现及本地验证完成；最终提交、推送及 CI 见 #571 交付回复，未创建正式版本，真机未验收。

### CACHE-001：远程缓存的落盘与命中必须共用音源校验

- 范围：外链下载、流式代理落盘、远程缓存命中与插件换源；songloft-org/songloft#570，基线 `6b3f38c923cf15358a1e7156c6290cac9d43b8c2`。
- 证据：HTTP 200 + 有效音频格式不能证明拿到了整曲；真实 10 秒 MP3 在旧逻辑 overlay 中经 200 / 206 两路持久化，播放接口还会通过 `song.CachePath` 直接返回旧提示音。恢复旧旁路后 13 个子场景失败，正常音频对照通过。
- 规则与 Done right：在统一移动入口调用现有 `source.Validate`；命中时校验，失败淘汰原文件及衍生文件并清理数据库路径。记忆技术参数须绑定文件身份、大小和修改时间，每次仍应用当前阈值与预期时长；取消不能当成坏文件。插件校验失败上报健康度并触发现有去重换源。真实 SQLite、HTTP、备用源写回及三轮 race 检查通过，详见[验证记录](docs/issue-570-verification.md)。
- 边界：后台整首校验不能撤回首播已传出的提示音；纯外链无跨插件候选，所有源失败时的播放器重试另行处理。macOS/OrbStack arm64、真实第三方音源和智能音箱 Not run。
- Seen 1× (2026-11-15)。状态：本地修复与验证完成；提交、CI 与版本可用性以 #570 的交付回复为准。

### CACHE-002 同曲的全量回源共用任务，按码率查找派生文件

- 本次涉及远程歌曲的预取、Range 播放及转码缓存。[songloft-org/songloft#587](https://github.com/songloft-org/songloft/issues/587)，基线 `2587f78`。
- 受控 HTTP 测试中，旧代码会在预取与流式补缓存交叠时发出第二次全量请求。先生成 128 kbps 派生文件时，目录回退也会把该文件选为原始播放的输入。
- 全量补缓存与预取按歌曲共享下载任务，补缓存取到任务后先查已有缓存。正式播放保留流式回源和 Range。基础缓存查找仅选择基础文件，转码缓存查找按格式、码率和其他转码选项匹配。
- Seen 1× (2026-11-25)。本地验证覆盖断开续拉、两路并发 Range 和真实 FFmpeg 码率对照。报告人的 Filen 与 L06A 尚待验证。

### HLS-001：跨域 CDN 资源需要可验证的代理授权

- 范围：HLS 电台播放列表、子列表、分片/key/init 与重定向；songloft-org/songloft#567，基线 `6115afb969ff1f4b7ced0fbe39d223350adb9e5c`。
- 证据：旧实现的隔离 overlay 在跨域子列表、切片/key 和不同端口回归中失败；仅代理同源资源会让播放器继续直连 CDN。报告人的线上源未提供，不能把本地夹具验证等同于该实例验收。
- 规则与 Done right：实际播放列表中的跨域 HTTP(S) 引用生成 HMAC 签名，绑定歌曲 ID、当前源 URL、端点类型和完整目标 URL；无签名请求保留同源校验，签名不绕过私网检查。入口与每次重定向均检查主机；相对引用以重定向后的最终 URL 解析。移除签名、入口私网检查或重定向检查的三个独立 overlay 均被 HTTP 回归抓到。详见[验证记录](docs/issue-567-verification.md)。
- 同次真实源补验：直播 `currentTime` 可从非零时间开始，不能只断言超过固定阈值；本次初始时间已约 54 秒但视频帧仍为 0。正确验证同时采样进度与解码帧数：CCTV-1 实播从 56.883789 到 58.927471 秒、30 到 81 帧，另核对真实分片直连/代理 SHA-256 相同；详见上述记录。
- Seen 1× (2026-11-14)。状态：实现与本地验证完成；提交、推送、CI 及版本可用性以 #567 后续交付记录为准。

### EVENT-001：成员变更事件必须来自已提交行

- 范围：歌单服务、QuickJS 事件及 SDK，songloft-org/songloft#563；基线 `c686994c13cb4a6611a29ef410b3f13236516158`。
- 规则：批量写入按已提交批次的实际 ID 发事件，不能使用输入列表或回滚前的计数；整表替换只发提交后的成员差集。单次大批量操作整批入队，避免仅因成员数超过队列容量而丢事件。空闲订阅身份只用于唤醒，新 VM 必须经当前权限重新注册。
- 证据与 Done right：真实 SQLite 外键失败回归在恢复旧批量方法的 overlay 下错误报告 501 行，实际仅 500 行提交；移除通知后回归缺少 add 事件，移除重载校验后回归继承已撤销权限。修复后的服务、HTTP、QuickJS 生命周期与超过队列容量的批量投递验证见[记录](docs/issue-563-verification.md)。
- 同次补充：成员时间必须独立于曲库时间；原子替换不得重建保留行。恢复旧清空／重建逻辑后，真实 SQLite 的保留时间回归失败。收藏失效通知在事务提交后唤醒长轮询，HTTP 优雅关闭前释放等待者；客户端经验记于子仓库。
- Seen 1× (2026-11-11)。状态：新功能机制验证及旧计数缺陷复现；提交前验证对象见记录；提交、推送与 SDK 发布以本批交付记录为准。

### COVER-001：动态封面候选不能共用过期上下文或修改时间

- 范围：歌单远程／本地封面回退，songloft-org/songloft#562。
- 规则：总远程预算只约束网络尝试，不能取消后续本地候选读取；动态地址更换候选时，旧文件的 `Last-Modified` 不能验证新文件。缩略图 ETag 须包含文件身份。
- 证据与 Done right：审核新增真实 HTTP 超时回归，两条路径在修复前均错误返回 404；更换为修改时间较早的成员封面时，旧实现误返回 304。分离远程上下文、继续读取本地候选，并在动态回退移除日期校验后全部通过。日志 `/tmp/songloft-562-review-{before,covers}.log`，详见 [验证记录](docs/issue-562-verification.md)。
- Seen 1× (2026-11-11)。状态：本地审核发现并修复，未提交或发布。

### COVER-002：封面代理应在出站前拦截本服务的封面引用

- 范围：歌曲和歌单远程封面，基线 `00162dd`。 [#579 用户报告](https://github.com/songloft-org/songloft/issues/579#issuecomment-7082650501)
- 证据与做法：受控 HTTP 夹具在修复前收到了相对路径、同实例绝对地址和重定向指向的封面请求。保存时拒绝已知的本服务封面引用，读取时在首个请求和每次重定向前检查，并对远程封面设置满载即返回的并发上限。测试断言拒绝路径没有出站请求，插件图片和歌单本地候选仍可读取。
- 同次封面超时验证：同一坏地址原先连续两次都等约 5 秒，增加 30 秒有界失败缓存后第二次直接回退。10 个不同坏地址并行时总耗时约 5 秒，1.5 秒的有效图片仍能返回，因此首个请求沿用原预算。
- Seen 1× (2026-11-23)。

### TAG-001：JSON 标签引用须与定义删除串行化

- 范围：共享歌单标签，songloft-org/songloft#562。
- 规则：普通 `INTEGER PRIMARY KEY` 会复用 ID；JSON 中的引用没有外键保护，删除、引用清理与绑定校验/写入要使用同一 UnitOfWork。元数据更新不得从旧对象恢复标签引用。
- 证据与 Done right：去掉清理的 Go overlay 在 ID 复用与旧对象回写回归中失败，保留 `tag:1`；实际实现通过无效批次回滚、系统标记保留、隐藏计数和跨实例备份测试。见 [验证记录](docs/issue-562-verification.md)。
- 同次审核补充：标签删除还须刷新客户端缓存的歌单元数据与绑定。Flutter 实际删除交互和 Lynx QueryClient 回归在修复前均读到旧 `tag:1`，补齐失效后通过；这不增加独立事件次数。
- 同次计数补查：歌单单个／批量删除及隐藏／恢复也须刷新标签目录中的可见歌单数；两端四种操作的缓存回归均在修复前失败。日志 `/tmp/songloft-562-review-counts-*-before.log`。
- Seen 1× (2026-11-11)。状态：本地实现，未提交或发布；这是机制回归验证，非新增线上事故。

### MOBILE-001：嵌入移动端后端必须先配置可写临时目录

- 范围：`mobile.Start` 与调用默认 Go 临时目录的服务；songloft-org/songloft#559，基线 `f1c4936d5a6dda299dd26cc3178beb61d5e71dce`。
- 证据：Android Bundle 启动时报 `mkdir /data/local/tmp/songloft-hls-*: permission denied`；Go 1.26 的 Android 默认临时目录是 `/data/local/tmp`。用文件充当不可用 `TMPDIR` 的新回归在旧实现下于 HLS 初始化失败，日志 `/tmp/songloft-559-before.log`。
- 规则与修复：移动入口在任何服务初始化前创建沙盒 `<dataDir>/tmp` 并设置 `TMPDIR`；不能只修复某一个 `MkdirTemp` 调用。目录创建失败须在打开数据库前返回；停止后保留环境配置，由各服务清理自己的临时文件。说明见 [Bundle 路径约定](docs/architecture_frontend.md#deployment-modes)。
- Done right：Linux amd64 / Go 1.26.0，修复后真实 SQLite、HTTP 健康检查、两次启动/停止、临时文件创建与 HLS 目录回收通过；`CGO_ENABLED=0 go test -tags dev,lite ./...`、同标签 vet 和冻结导出面检查通过。日志 `/tmp/songloft-559-{after,tests,vet}.log`。
- 剩余验证：移动入口 `-race -count=3` 失败，暴露插件管理器异步 Start/Close 的既有竞态；隔离旧入口、使用正常系统临时目录的快速启停同样失败，证据 `/tmp/songloft-559-{race,baseline-race}.log`。本次未修改插件生命周期；Android/iOS 打包和真机 Not run（未配置工具链/设备）。
- Seen 1× (2026-11-06)。状态：权限修复与本地验证完成；提交、推送和 CI 状态以 #559 后续回复为准；竞态单独待处理。

### CI-003：Android Bundle 连续编译必须释放 runner 磁盘

- 范围：主仓库 Go gomobile + Flutter Android 发布；基线 `299c4254ae4d4dd3b91cbcfa0b82830869d48e6d`。
- 证据：2026-11-04，[v2.13.8 构建](https://github.com/songloft-org/songloft/actions/runs/41826126515) 在 `mergeReleaseNativeLibs` 仅剩 76 MB，随后报 `No space left on device`；服务器/Docker 成功不能证明 Android Bundle 已发布。
- 规则与修复：在 GitHub 托管 Ubuntu runner 上先移除本任务不用的 .NET、Haskell 与 CodeQL 工具链；AAR 生成并检查非空后清理 Go 编译/测试缓存，再进入 Flutter 构建。保留 Android SDK/NDK、Java、模块缓存和 AAR；输出磁盘用量，不跳过 ABI 或 JNI 校验。
- Done right：修复版本 `d34b8b8a7a720065d13fccf4497785d7fb066d5f` 的 [Android job](https://github.com/songloft-org/songloft/actions/runs/41864164882) 释放约 11 GB，进入 Flutter 前有 96 GB 可用；ARM64/ARMv7/x86_64 APK、三项 JNI 检查和前后端补丁全部通过并上传。远端 Quality、本地 Go 测试/vet、59 项脚本测试及 actionlint v1.7.12 通过。原生设备运行 Not run，本次仅修改构建资源管理。
- Seen 1× (2026-11-04)。状态：Android 构建修复已验收；首轮 Apple job 因 hosted runner 分配失败取消，2026-11-05 重跑后整轮 CI 通过，[v2.13.9](https://github.com/songloft-org/songloft/releases/tag/v2.13.9) 的 41 项资产完整发布。下载的版本文件和六份 Android 补丁清单均核对为 `d34b8b8`。

### CUE-001：传统编码不能按解码成功或出现汉字判定

- 范围：外部 CUE 编码检测，songloft-org/songloft#554；基线 `5a9bed40ec8542acf72f5afb71074a8046245214`。
- 证据：报告人的 CP950 / UTF-8 同内容样本在旧实现下产生不同的专辑、艺术家和 16 首曲目；旧 `tag.FixEncoding` 优先接受含汉字的 GBK 结果，甚至带有 U+FFFD。另一个回归确认同一 Big5 输入也能无替换字符地解码为不同的 GB18030 文本，仅拒绝替换字符仍不足。
- 规则与修复：合法 Unicode 保持原文；传统编码结合统计置信度和候选差距，解码结果另查替换字符与异常控制字符。无法判定时返回可操作的 UTF-8 转换提示，不用尝试顺序静默猜测。重新导入必须在成功解析后才删除旧记录。
- Done right：旧解析器的隔离 Go overlay 使新增解析与真实 SQLite 入库回归失败，修复后通过；实际临时后端 HTTP 扫描与重新导入核对全部 16 首曲目。最终对象、命令、日志和边界见 [验证记录](docs/issue-554.md)。
- Seen 1× (2026-11-03)。状态：本地修复与验证，未提交、推送或发布。

### CUE-002：跨文件曲目归属以新文件中的 INDEX 01 为准

- 范围：多文件 CUE 扫描，songloft-org/songloft#625。合并版 `a7d39ef` 将缺少 `INDEX 01` 的曲目移到下一文件。通过 HTTP 扫描两份生成的 FLAC 后，两首都指向第二个文件，第一首时长为零。
- 规则与验证：只在新 `FILE` 块的下一个 `TRACK`、`FILE` 或文件结束之前找到可解析的 `INDEX 01` 时间戳时跨文件归属。三种边界和损坏时间戳的用例在合并版失败、修复后通过。HTTP 扫描和 SQLite 核对覆盖缺索引或时间戳损坏的旧 CUE、EAC 将 pregap 附在上一文件末尾的 CUE 和标准单文件 CUE。Seen 1× (2026-12-07)。

### DOC-001：仓库中存在的相对链接不一定是文档站路由

- 范围：主仓库 VitePress 文档引用子仓库验证记录，songloft-org/songloft#550；提交 `24b05df18c03630968fd0aead904d1f68a349809`。
- 证据：[Pages CI](https://github.com/songloft-org/songloft/actions/runs/41391858600) 报 4 个死链接。`../clients/...` 文件虽然在工作区存在，目标却不在 VitePress 文档根下，也未列入同步清单。
- 规则与修复：跨到未同步的子仓库文档时使用固定提交的 GitHub 源码链接；文件存在性检查不能替代完整文档构建，不关闭死链接校验。
- Done right：中英四个链接改为已推送子提交；执行 `npm run docs:build` 验证，日志 `/tmp/songloft-550-delivery-docs.log`；最终本地和 CI 结果以本批交付记录为准。
- 根 README 的飞牛打包说明也受此约束。`9058e8b` 的两种语言 README 相对引用 `integrations/fnos/`，同步后的快速开始页出现死链接。给未同步到站内的打包指南使用对应语言的 GitHub 链接，并验证两个生成页面。 [Pages CI](https://github.com/songloft-org/songloft/actions/runs/47484138377)
- Seen 2× (2026-11-02、2026-12-05)。

### PLAYLIST-002：内置身份保护不能禁止成员排序

- 范围：歌单歌曲 reorder / move / sort 与两客户端，songloft-org/songloft#550；基线 `71635ae30ec76a6a0a8bf4efa94304fe2276a057`。
- 规则：分别核对歌单身份与成员操作的保护条件；允许调整收藏成员位置，同时保留内置歌单的名称、类型、标签、隐藏和删除约束。
- 证据与 Done right：新增真实 SQLite / HTTP 回归在旧代码下 12 项均因 403 失败；修复后三端点、持久顺序、成员集合、内置身份与删除保护通过。两客户端的真实拖动、后端位置和刷新读取分别核对，不能从普通歌单外推内置行为。最终对象、日志与未验设备见 [记录](docs/issue-550.md)。
- Seen 1× (2026-11-02)。状态：本地修复与验证，未提交、推送或发布。

### AUTH-001：永久设备凭证必须与登录会话区分身份

- 范围：认证中间件、Token 管理与两客户端永久访问 Token；songloft-org/songloft#546，基线 `022a56cebe4b4b6bc1ff7ca043f56d426bddaf71`。
- 风险核对（非线上事故）：现有 `/auth/tokens` 返回完整登录凭证，原路由只有通用认证。新增永久 Token 若直接复用通用认证即可调用该接口，会绕过「只能用正常登录会话管理 Token」的产品边界；仅保护新增创建接口不足。
- 规则与实现：认证服务从持久记录确定凭证类型，中间件把身份类别传入上下文；旧、新 Token 管理及退出登录路由都用 `RequireLoginSession`。永久凭证每次查库，不复用 JWT 的有效状态缓存，保证撤销影响后续请求。
- Done right：真实 SQLite 服务/HTTP 测试覆盖 Access/Refresh/插件/永久凭证、两种认证传法、跨实例立即撤销及重启。隔离 overlay 移除登录身份检查，`TestPersonalTokenHTTP` 因创建返回 201 而非 403 失败；移除撤销检查，生命周期测试因已撤销凭证仍被接受失败。正向及 race 通过，证据 `/tmp/songloft-546-negative-{session,revocation}.log`、`/tmp/songloft-546-go-race.log`，最终源码身份见 `/tmp/songloft-546-verification.json`。
- Seen 1× (2026-10-28)。状态：新功能的身份与撤销边界验证经验；提交、推送及 CI 按本批交付记录核对，真实设备边界见 [#546](docs/issue-546.md)。

### CI-002：ffprobe 包哈希必须按字段读取，不能截取整段 CSV

- 范围：`TestHLSTranscodeRealFFmpeg` 的视频复制校验；基线 `af5a4b3873ba72e9918ddf661da87ae563448d36`。
- 失败证据：2026-10-27，[Quality](https://github.com/songloft-org/songloft/actions/runs/40443632206) 在 Ubuntu / FFmpeg 6.1.1 报 `video packet 39 changed`；同一旧测试在本地 FFmpeg 5.1.7 重复十次通过。旧解析器从 CSV 的 `SHA256:` 截到行末，混入后续字段。真实源文件与首分片的第 39 包哈希相同，但源文件该包带 MPEG-TS Stream ID，分片末包不带；[ffprobe 6.1.1 源码](https://github.com/FFmpeg/FFmpeg/blob/n6.1.1/fftools/ffprobe.c)先输出 `data_hash` 再输出 side data，旧比较因此依赖输出布局。
- 规则与修复：用 JSON 的 `packets[].data_hash` 比较压缩载荷，保留包顺序、非空输出、SHA-256 字段有效性及逐包相等校验。CSV 附加元数据变化不能当成视频重编码证据；不跳过检查、不放宽比较，也不改 FFmpeg 业务参数。
- Done right：Linux amd64 / Go 1.26.0 / FFmpeg 5.1.7，`CGO_ENABLED=0 go test -tags dev,lite ./...`、同标签 vet、59 项脚本测试、格式及 diff 检查通过。隔离 Go overlay 将视频复制改为 libx264 重编码，新测试按预期因第 0 包哈希变化失败，证明仍能检测真实数据变化。日志、工具版本和版本对照证据位于 `/tmp/songloft-ci-hls-20261027/`；Ubuntu 6.1.1 及推送后同一 SHA 的 CI 结果按交付记录核对。
- Not run：Safari、真实 IPTV 源及真机播放；本次仅修正测试解析，未改变服务端播放行为。
- Seen 1× (2026-10-27)。状态：测试兼容性经验，与缺少 FFmpeg 依赖的 CI-001 分开记录。

### CI-001：媒体集成测试的外部工具必须在质量作业显式安装

- 范围：主仓库 Release/Quality、HLS 转码测试；songloft-org/songloft#541、songloft-org/songloft#542。
- 失败证据：2026-10-27，指针提交 `b4ceafab36c6d6ec6e29df260f95a081f8c0acd5` 的 [Quality](https://github.com/songloft-org/songloft/actions/runs/40440501499) 未安装 ffmpeg，HLS 失败/取消/关闭测试在探测上游前返回「ffmpeg 未配置」，真实媒体夹具也无法运行，后续打包全部跳过。
- 规则与修复：涉及真实 ffmpeg/ffprobe 的测试，CI 在运行测试前显式安装并输出两者版本；不能用扩充 Skip 或改预期状态码掩盖缺失依赖。`release.yml` 的 Quality 统一安装 Ubuntu ffmpeg 包。
- Done right：Linux amd64 / Go 1.26.0 / FFmpeg 5.1.7，`CGO_ENABLED=0 go test -tags dev,lite ./...`、对应 vet、59 项脚本测试及 actionlint v1.7.12 通过；Go 测试复用同源缓存。日志 `/tmp/songloft-542-quality-{go,vet,scripts}.log`、`/tmp/songloft-542-actionlint.log`。CI 新运行的实际安装、测试与打包状态以修复提交的 GitHub 记录为准。
- Seen 1× (2026-10-27)。状态：经验；本次只补 CI 依赖，不改 HLS 业务行为。

### HLS-001：按真实输入容器验证 FFmpeg 参数，探测成功不代表转码命令可用

- 范围：远程视频 HLS 转码，songloft-org/songloft#541；基线 `041d34d7e9387b60ed8126022071f731a7268aa6`。
- 失败证据：2026-10-26，初版将 HLS demuxer 的 `-allowed_extensions ALL` 放到所有输入命令；ffprobe 对真实 H.264 + MP2 TS 源探测成功，ffmpeg 却在生成首片前报 `Option allowed_extensions not found`。隔离 overlay 恢复此参数，`TestHLSTranscodeRealFFmpeg` 在 0.41 秒按同样原因失败，日志 `/tmp/songloft-541-negative-demux.log`。
- 规则与修复：不要把特定 demuxer 的选项放进共用输入参数；网关给改写资源保留允许的媒体后缀，使用通用协议/容器限制，普通 TS 输入无需 HLS 专属参数。测试分别覆盖直接 TS 与主列表→子列表→TS 分片的完整执行链。
- Done right：Linux amd64 / Go 1.26.0 / FFmpeg 5.1.7，真实视频包 SHA-256 逐包不变、输出 AAC-LC 双声道 48kHz、滚动窗口、会话回收、定向 race 和实际后端 HTTP 验证通过。日志 `/tmp/songloft-541-race-complete.log`，实际进程与目录回收证据 `/tmp/songloft-541-smoke-rln_xh54/result.json`。另一个 overlay 去掉会话归属判断时，回归按预期因跨客户端读取成功而失败，日志 `/tmp/songloft-541-negative-owner.log`。
- Not run：iPhone Safari、报告人的实际 IPTV 源及其他系统真机；后端/媒体验证不替代设备播放验收。
- Seen 1× (2026-10-26)。状态：经验；主仓库后端实现与验证完成，发布及 Safari 实测以 #541 后续证据为准。

### PLAYLIST-001：内置歌单的展示偏好与隐藏歌曲语义必须分开核对

- 范围：首页收藏展示、客户端菜单及服务端歌单可见性，songloft-org/songloft#532。
- 失败证据：2026-10-21，[初次回复](https://github.com/songloft-org/songloft/issues/532#issuecomment-6308512268)将普通歌单的隐藏操作套用于内置「收藏／电台收藏」。实际 Web 截图显示内置「收藏」菜单只有置顶；Flutter/Lynx 菜单与后端 `/playlists/{id}/visibility` 均明确限制内置歌单。[更正及截图](https://github.com/songloft-org/songloft/issues/532#issuecomment-6309354674)已发布。
- 规则：解释操作前核对目标对象的身份条件、实际菜单和后端限制，不能仅从普通对象的调用链推断内置对象可用。设计首页展示时同时追踪 `hidden` 标签的消费者：歌曲列表默认排除隐藏歌单内的歌曲，因此首页卡片显示偏好必须独立保存。
- Done right：本次经用户确认，在两客户端新增独立、按服务器与账号保存在本机的首页显示开关；按内置 ID 与 `built_in` 识别，不改收藏成员或标签。测试、实际浏览器及未跑项分别记录在 [Flutter](clients/player-flutter/docs/cn/issue-532.md) 与 [Lynx](clients/player-lynx/docs/project/issue-532.md)，最终结果绑定各自工作树，不外推为原生设备或已发布版本。
- Seen 1× (2026-10-21)。状态：经验；实现与验证完成，提交、CI 与版本状态以 #532 后续回复及交付验证记录为准。

### 剪贴板权限确认要绑定发起请求的插件页面

- [songloft-org/songloft#647](https://github.com/songloft-org/songloft/issues/647) 的公共桥接回归在旧脚本上因缺少 `host.readClipboard` 失败。新增测试覆盖未点按、旧 WebView 缺少 `navigator.userActivation`、不同页面生成独立标识，以及页面失效后不返回文本。
- 宿主在用户确认后读取剪贴板。Lynx 在执行回执时核对发送请求的文档，因为 WebView 可能在回复排队期间换页。旧 WebView 用仍在派发的可信点击作为入口条件。Seen 1× (2026-12-21)。

### 宿主新方法需要覆盖插件 SDK 的公开入口

- 范围为 [songloft-org/songloft#599](https://github.com/songloft-org/songloft/issues/599)，主仓库基线 `2b7fa6d`，工具链基线 `841bf8e`。
- 双端已支持通用桥接调用，但直接使用注入的 `player.openPlayer()` 或 `player.openQueue()` 会找不到方法。运行实际 `common.js` 的新增回归在补接口前以 `is not a function` 失败。
- 宿主分发、公共脚本和两个 SDK 的公开导出都要核对。修正后验证 WebView 与 iframe 请求回执、Lynx 回复确认、宿主错误传递，以及构建后的 ESM、CommonJS 和原生 Lynx 导入。
- Seen 1× (2026-11-28)。

### JSPLUG-002：客户端 SDK 的方法存在不等于宿主传输可用

- 范围：公共资源 `internal/jsplugin/assets/common.js` 的 Flutter / Lynx / iframe 宿主桥；无关联 Issue，基线 `32ca05ccab18a68133ab1ccb776460610c835726`。
- 证据：2026-10-20，旧 `isHostAvailable/invokeHost` 只识别 Flutter callHandler 与 iframe，Lynx 原生顶层 WebView 即使已有业务分发器，仍判定为无宿主。新真实脚本回归在隔离旧资源下失败 5 项、保留 Flutter/iframe 2 项通过。
- 规则与修复：按宿主实际入口分别接 Android `LynxWebViewBridge`、iOS `webkit.messageHandlers.nativeApp`、HarmonyOS `LynxJSBridge`，再验证带请求 ID 的成功/错误回执、超时清理和状态退订。不能只 mock 分发器便宣称 SDK 可用；原生壳、公共资源与客户端分发器分别核对。
- Done right：未提交工作树下 `node --test scripts/tests/plugin-client-bridge.test.mjs scripts/tests/plugin-theme-appearance.test.mjs` 9 项通过，`go test ./internal/jsplugin` 通过。Lynx 的完整接口、实际商店插件和平台验收记录见子仓库 `docs/reference/plugin-client-sdk.md`；原生 URL 参数只由嵌入页添加，外部浏览器入口不带该标记。
- Not run：iOS/HarmonyOS 编译及三端原生设备 Cookie store；受控消息入口不替代原生页面验收。
- Seen 1× (2026-10-20)。状态：经验；未提交、推送或发布。

### JSPLUG-001：常驻插件的后台 pump 不能用固定周期轮询推进异步链

- 范围：`internal/jsplugin` 的后台定时器协程与 `internal/jsruntime` 的异步唤醒通道，影响所有常驻 JS 插件；失败实例为 [songloft-org/songloft-plugin-miot#119](https://github.com/songloft-org/songloft-plugin-miot/issues/119)。
- 失败证据：2026-10-20，基线 `7c9f9f341865514d8e606bdb90e01ac92e148208` 的 `runTimerProcessor` 用固定 500ms ticker，脱离 `ExecuteJS` 的后台异步链每个 await 续作都要等下一个 tick。报告人[日志](https://github.com/songloft-org/songloft-plugin-miot/issues/119#issuecomment-6281088024)显示模型首字 `first_content_ms=1022`，播报下发却到 `speech_dispatch_ms=9499`；同一轮里 Go 侧 `doHTTPRequest` 的真实 RTT 为 848/294/103/245ms，而 JS 侧观测到的对应时刻是 43.652/44.151/47.145/47.644，全部落在 500ms 网格上。新增的 `TestTimerProcessor_BackgroundChainIsNotPumpBound` 在 overlay 隔离的旧实现下，10 跳链 2 秒只推进 4 跳而失败。
- 规则与修复：pump 协程由 `asyncSignal` 即时唤醒，否则睡到 `GetNextTimerDeadline`，两者都没有才退回 500ms 兜底；下限 `minWakeInterval = 10ms`，避免已到期定时器在 VM 锁被长请求占用期间空转。`executeInEnv` 返回时 `signalAsync` 一次——插件在本次调用里新注册的定时器（`onInit` 起后台轮询、`onHTTPRequest` 用 `setTimeout(fn, 0)` 把任务甩到后台）对已经睡下的 pump 协程不可见。排查插件延迟时先把宿主侧网络时间戳与 JS 侧观测时刻对齐，差值落在固定网格上就是 pump 周期，不是上游慢。
- Done right：Linux amd64 / Go 1.26.0 / Node 26.5.0，基线 `7c9f9f341865514d8e606bdb90e01ac92e148208` + 本次未提交工作树。`make check`（含 gofmt、`go vet`、全量 Go 测试）通过；新回归普通模式 `-count=20`、`-race -count=5` 均通过；用 `go test -overlay` 装回固定 ticker 的旧实现时按预期失败（2 秒 4/10 跳）。日志 `/tmp/songloft-119-20261020/go-{before,after,race}.log`。写回归时不能在等待期间调用插件：`InvokeHTTP` 走的 `ExecuteJS` 自带事件循环，会替 pump 协程把链推完，从而掩盖回归；耗时上限也不要绑死在 VM 实际速度上，按旧轮询网格的几分之一取值才在 `-race` 下稳定。
- Not run：真实音箱与长期运行；端到端延迟收益来自日志推断，未在设备上复测。插件侧的配套改动见子仓库 MIOT-011。
- Seen 1× (2026-10-20)。状态：经验；真机复验与发布另行核对。

### DOCKER-001：在线升级必须按运行架构选包，并在替换前拒绝执行失败

- 范围：Docker 在线/上传升级和启动时底包恢复，songloft-org/songloft；无关联 Issue。
- 失败证据：2026-10-19，基线 `341b49695b3a7763c2ead5e5b43f228d0dcbd3de` 的下载后缀写死 `linux-amd64`，ARM 镜像因此选错包；`TestBinary` / `ValidateBinary` 忽略除超时外的所有执行错误。隔离旧实现后，错架构、HTML、截断、非零退出和无版本输出的回归均失败。Linux amd64 Docker 用修改 ELF machine 的本地文件复现：显示升级完成、文件被替换，随后重启循环；启动脚本在打印坏文件版本时受 `set -e` 影响，尚未进入 unknown 恢复分支就退出。
- 规则与修复：用运行程序的 `runtime.GOOS/GOARCH` 对齐 Release 的 `linux-amd64/linux-arm64/linux-armv7` 命名，保留底包 full/lite 选择；替换前检查 ELF machine/class，并要求 `-version` 成功退出且含 Songloft 版本。在线和上传确认共用校验，失败不备份、不替换、不重启。启动脚本不信任失败的版本命令，诊断输出失败不阻断底包恢复。
- Done right：本次未提交工作树，Linux amd64 / Go 1.26.0；`CGO_ENABLED=0 go test -tags dev,lite ./...`、同标签 `go vet ./...`、定向 `CGO_ENABLED=1 go test -race` 与 52 项 `node --test scripts/tests/*.test.mjs` 通过；arm64、armv7 的服务测试交叉编译通过。真实 Docker 验证坏架构/HTML 被拒绝且旧文件哈希不变、零重启，lite 正常升级和 PUID/PGID=1000 升级后进程版本正确，以及坏文件恢复底包。Docker Chrome 实际登录、点击设置→关于与更新→升级，full 服务重启一次后返回目标 commit，落盘文件 SHA-256 与候选一致，刷新后显示已是最新。
- 证据：`/tmp/songloft-docker-upgrade-20261019/` 中的 `regression-{before,after}.log`、`entrypoint-{before,after}.log`、`backend-tests.log`、`vet.log`、`race.log`、`scripts.log`、`docker-results.json`、`browser-result.json`、`browser-upgrade.png` 和 `validation.json`。旧启动脚本在新增恢复回归中失败 2 项，修复后通过；下载通过本地 GitHub 代理夹具提供，非线上发布包验收。
- Not run：ARM 真机、ARM 容器实际运行和正式发布/远端 CI；后缀矩阵及交叉编译不替代 ARM 实机升级。既有故障实例可先停止容器，保留数据库并将 data 卷的 `songloft` 可执行文件改名备份，再启动从镜像底包初始化。
- Seen 1× (2026-10-19)。状态：经验；正式发布与 ARM 实机验收另行核对。

### WEB-001：依赖中存在 SharedArrayBuffer 不等于页面必须启用跨源隔离

- 范围：完整版嵌入 Lynx Web 的部署评估，songloft-org/songloft 与 songloft-org/songloft-player-lynx；无关联 Issue。
- 证据：2026-10-16，父仓库 `d59b12e373525e5dea546ba6531931a01af42c8e`、Lynx `9ced2b895376dfc829895100db70530bf8ac4426`。初次调查沿用部署文档和 CORP 注释，将 RPC 库中的 SAB 同步分支误判为启动硬依赖。实际 `web-core 0.23.1` 的 33 个内部端点全部为异步；Docker Chrome 121 在无 COOP/COEP 的局域网 HTTP、localhost 子路径及 HTTPS 中，页面与两个 Worker 的 SAB 均为 `undefined`，仍完成登录、真实媒体播放/seek/暂停/切歌、收藏后端持久化和刷新会话恢复。
- Done right：核对实际调用端点，并在无安全上下文、无隔离头、无 SAB 的真实浏览器中验证关键动作；用媒体时间与后端状态辅助截图，不从依赖库符号存在推导部署门槛。HTTPS 场景仅在本次浏览器会话忽略测试证书错误，另用测试 CA 验证 TLS 链；未修改系统信任。证据位于 `/home/hanxi/work/songloft-review/lynx-full-20261016/` 的 `rpc-audit.json`、`logs/*-final.json` 与 `screenshots/`。
- Not run：Firefox、真实 Safari、插件双引擎和长后台；不将已验收的核心流程外推为所有浏览器/插件均无 SAB 需求。HTTPS 对剪贴板、Wake Lock 等能力的要求独立存在。
- 后续落地：用户验收预览后授权默认切换及提交推送。构建脚本分离父/子仓库 tag、SHA 和元数据，显式执行引擎补丁、拒绝测试桥产物并预压缩 bundle/WASM；嵌入页增加 Go 可替换的 base 标签，旧脚本在新回归中失败。本地 Lynx 3543 项、84 项发布检查、后端全量及 42 项脚本检查通过，根/子路径 19 项实际动作及旧书签启动通过。证据 `/home/hanxi/work/songloft-review/lynx-default-20261016/`；最终提交、CI 与 dev 产物另按同一 SHA 验收。
- CI 后续：子仓库归档检查将 base 标签误当作资源，已补实际打包→归档→校验回归及 HTMLParser 修复；base 仅由父仓库通过 `--go-embed` 启用，保留普通 embedded 静态包的子目录部署，最终 87 项发布检查通过。见 [Lynx WEB-001](clients/player-lynx/LESSONS.md)。旧构建取消后重新按最新 gitlink 验收，不将取消视为通过。
- Seen 1× (2026-10-16)。状态：经验；同一事故不递增，不打正式版 tag。

### SORT-001：歌单文字排序必须在分页前统一生成拼音键

- 范围：歌单歌曲分页、播放定位 ID 列表及永久名称排序，songloft-org/songloft#524。
- 失败证据：2026-10-15，基线 `cffffe39a05f32df6651e3e47acefb4692b8b533` 的 `applyPlaylistSongOrder` 直接按 SQLite 文本编码排列，中文首字母跳动、英文大小写分组；新回归在旧实现下的 title/artist/album 双方向均失败。隔离旧 filters.go 后，永久 name_asc/name_desc 回归也因错误顺序失败，日志 `/tmp/songloft-524/{before,permanent-before}.log`。
- 修复：本次工作树注册确定性 SQLite 拼音键函数，保留非中文字符、忽略大小写及首尾空白，由同一个排序构造器在 LIMIT/OFFSET 前使用；等值键继续按 position 同方向排序。多音字使用字典默认读音，不承诺词组语境识别。两个客户端将「标题」菜单明确为「歌曲名称」。
- Done right：真实内存 Repository 回归覆盖简繁中文/英文混排、大小写与同音等值、四页拼接、搜索、数字/自定义顺序；文件数据库双连接验证函数注册。后端完整测试/vet、定向 race 和 8 组真实 HTTP 场景通过；30,000 首合成曲目的中间页约 344ms、完整 ID 约 263ms，二者顺序一致（单次本机采样，非性能保证）。证据 `/tmp/songloft-524/{backend-focused,race,perf}.log`、`api-result.json`。
- Seen 1× (2026-10-15)。状态：经验；Android 原机验收与发布状态另行核对。

双客户端中英文 390px 浏览器实测名称升降序、艺术家排序、后端偏好保存及重新进入恢复通过，页面异常为零；证据 `/tmp/songloft-524/{flutter-browser,lynx-browser,validation}.json`。浏览器验证不替代 Android 真机验收。

### PLUG-001：插件版本兼容性需要核对更新入口的比较规则

- 范围：插件清单校验、服务端更新检查与安装、Flutter/Lynx 插件商店及 GitHub 发现页。
- 证据：2026-10-14，为 [songloft-org/songloft#495](https://github.com/songloft-org/songloft/issues/495) 准备补丁版时，先核对构建器与服务端便拟使用 `v2026.10.14.1`；用户要求继续核对完整升级链路后，发现各入口并不统一。主仓库 `6b050ff34c52f8140063e373319692814b030ec0` 的构建器/宿主清单正则接受四段，`CompareVersion` 逐段比较，真实 Repository + HTTP fixture 的 `CheckUpdate`/非强制 `DownloadUpdate` 完成 `2026.10.14 → 2026.10.14.1` 安装；已发布 v2.13.1 的服务端比较实现相同。
- 限制：Flutter `a0b2ae17194dd0a1acdaa7c0050ca4681e119c07`、Lynx `9a92929f5f33efdefecc1a01632cb8270ebdc59b` 的普通插件源比较可识别第四段，但 GitHub 发现页分别调用 `comparePluginVersions` / `compareStableVersions`，严格只接受三段，四段比较返回未知，不显示更新提示。这不是所有插件升级都失败，也不能宣称所有入口均兼容。tag 可带 `v`，清单中的 `version` 必须不带。
- Done right：实际执行 Go 清单/更新/下载/安装链路和两客户端的源码比较函数；三段 `2026.10.15` 在这些比较入口均识别为新版本，本次发布采用该版本，不修改客户端原生升级协议。证据在 `/tmp/songloft-495-20261014/version-upgrade-probe.log`、`version-probe_test.go`、`client-version-probe.dart`。临时 Go 测试已清理，未修改产品代码。
- 规则：发布新版本格式前核对所有相关入口，区分打包/安装可接受与 UI 能否提示更新；不以日期/semver 文案代替实际校验。不能为插件比较直接放宽客户端原生应用升级协议。
- 后续修复：按用户要求改为自动四段日期版本发布，Flutter/Lynx GitHub 发现页采用插件专用三/四段比较，原生应用与最低宿主版本比较仍只接受三段。回归覆盖 `.9 → .10`、跨日、三段与 `.0` 相等，以及更新按钮和对应包安装请求；旧 Lynx 发现页在新增交互用例中显示 Reinstall，修复后显示更新版本。
- 迁移规则：既有 `2026.10.15` 与 `2026.10.15.0` 数值相等，首次迁移从 `.1` 开始；北京时间日期追上前沿用该前缀，下一新日期从 `.0` 开始。构建器、Go 安装链路接受四段不代表旧客户端发现页自动获得该能力。
- Not run：各历史客户端发布包的完整矩阵、真机安装；交互回归不证明已安装旧客户端能提示四段更新。
- Seen 1× (2026-10-14)。状态：经验，当前源码的四段插件比较已统一；历史客户端边界保留。

### FLOW-001：关联 Issue 的修复推送后，主动交付待确认的回复草稿

- 范围：主仓库与子仓库的开发交付及 Issue 沟通。
- 失败：2026-10-13，songloft-org/songloft#495 的修复 [songloft-org/songloft-plugin-miot@1cb1b52](https://github.com/songloft-org/songloft-plugin-miot/commit/1cb1b5214612e9fe611e8d8c61bfa47d5fc2f579) 已推送，v2026.10.14 已发布并同步主仓库 [540bf0c](https://github.com/songloft-org/songloft/commit/540bf0c76f87f08ba54dec1573cf9922126ad68c)，交付却未准备并展示 Issue 回复草稿。用户追问后才明确安排回复，造成额外往返。
- 修复：当前未提交的流程更新，在 AGENTS、AI 流程及 dev-flow 中要求推送后主动展示完整草稿、目标 Issue 和具体评论确认动作；已有适用评论授权直接执行。草稿跟随 CI/发布结果更新，评论与关闭分别授权。
- Done right：用户明确要求回复后，发布说明已[发表并回读验证](https://github.com/songloft-org/songloft/issues/495#issuecomment-6147071915)，说明可用版本、实际验证和真机/时长差异的验收边界。新增「主动草稿 → 确认 → 发表」流程的后续实用验证待补，不能把本次补发视为已验证该完整流程。
- Seen 1× (2026-10-13)。状态：按用户明确要求立即纳入 [关联 Issue 回复](docs/ai-development.md#关联-issue-回复)，不等待经验次数门槛。

### TEST-001：临时目录清理失败要核对后台文件写入

- 范围：Go 插件生命周期、异步字节码缓存与测试临时目录。
- 规则：`TempDir RemoveAll: directory not empty` 不能直接归为环境问题或用延时掩盖；检查测试结束和后台写盘的先后顺序。重跑通过只证明该次检查通过，不代表生命周期竞态已修复。
- 失败：2026-10-14，songloft-org/songloft#518 的父指针提交 [`405e8a0`](https://github.com/songloft-org/songloft/commit/405e8a0f2697bac53c3311567fdca025256335df) 在 [CI 首轮](https://github.com/songloft-org/songloft/actions/runs/38526078645/attempts/1) 的 `TestManager_ReloadPlugin` 清理阶段报错。日志先出现管理器关闭，再出现 `bytecode cached`；本批只改客户端指针，未改 Go 源码。
- 调查与处理：`JSService.Load` 异步执行字节码编译及缓存写入，关闭流程未等待该写盘；证据指向后台写盘与临时目录清理竞态。同一 SHA 本地 `CGO_ENABLED=0 go test -tags dev,lite ./internal/jsplugin -run '^TestManager_ReloadPlugin$' -count=30` 通过；失败作业重跑后 Quality 通过。日志在 `/tmp/songloft-518-{parent-ci-failed,reload-repeat}.log`。本批未修复该后台任务生命周期，后续应补确定性回归与退出等待。
- Done right：保留首轮失败、实际 SHA 与重跑结果；若修复生命周期，验证关闭返回后不再写缓存，再清理临时目录，不把单次重跑当成修复证明。
- 后续证据：v2.13.2 的 `c2ecbf9f924528b75106daa56f1cfe087f91377f` 在 [Release 首轮](https://github.com/songloft-org/songloft/actions/runs/38605138465/attempts/1) 的 `TestManager_ReloadPlugin`、[第二轮](https://github.com/songloft-org/songloft/actions/runs/38605138465/attempts/2) 的 `TestIdleWakeup_HTTPRequestReloadsEvictedPlugin` 均出现关闭后 `bytecode cached` 与临时目录清理失败。2026-10-15 排查确认该 SHA 的 `JSService.Load` 仍用未等待的 goroutine 编译并写缓存，`Stop` / `Manager.Close` 未等待缓存任务；属于同一未修复生命周期问题的后续证据，不增加独立事件次数。日志在 `/tmp/songloft-run-38605138465-{attempt1-failed,failed}.log`；本次只调查，未修复或重跑 CI。
- 修复与验证（2026-10-15）：本次修复在 `JSService.Load` 持锁登记缓存完成信号，后台任务退出时关闭；`Stop` 在无锁等待整个编译及写盘完成后才执行生命周期清理，因此卸载、重载和管理器关闭也会等待。新增 `TestBytecodeCache_ShutdownWaitsForCompletion`，通过日志屏障阻塞真实缓存任务，覆盖 stop/unload/close；用 Go overlay 隔离加载旧 `service.go` 时三项均因提前返回失败，修复后三项通过。Linux amd64 / Go 1.26.0 / Node 22.17.1，基线 `3bbea95fa9eba7519eed1e4e000123923d78e3b4` + 本次工作树：`CGO_ENABLED=0 go vet -tags dev,lite ./...`、`CGO_ENABLED=0 go test -tags dev,lite ./...`、`node --test scripts/tests/*.test.mjs` 全通过；新回归与上述两项原失败测试重复 30 轮通过，同组 `CGO_ENABLED=1 go test -race -tags dev,lite` 通过。证据在 `/tmp/songloft-cache-{before,regression,repeat,all-tests,vet,scripts,race}.log`。Not run：各原生平台实机验证；本次未修改客户端或 API。
- Seen 1× (2026-10-14)。状态：经验，本次提交修复缓存任务的停止等待；远端构建结果另行核对同一 SHA。

### TEST-002：并发事件回归必须同步请求就绪与回调完成

- 范围：Go / QuickJS 入站 WebSocket 与挂起 HTTP 请求的集成测试。
- 失败：2026-10-15，songloft-org/songloft#520 的指针提交 `8252cb762e8363283a860c3a091748a0aadb4b02` 在 [CI 首轮](https://github.com/songloft-org/songloft/actions/runs/38670932842/attempts/1) 的 `TestInboundWebSocketHostEventDeliveredDuringHTTPRequest` 返回空事件列表；本批没有修改运行时代码。本地 `CGO_ENABLED=0 go test -tags dev,lite ./internal/jsplugin -run '^TestInboundWebSocketHostEventDeliveredDuringHTTPRequest$' -count=30` 也复现同一失败。测试用固定 100ms 推断 HTTP 已清空列表，再以 500ms 定时器返回，未同步真正的请求开始与 close 回调。
- 规则与修复：使用 WebSocket `socket-ready` / `http-started` 消息建立先后顺序，HTTP Promise 由 close 回调记录事件后完成；Go 侧设置读与请求截止时间，只用于失败收敛，不把延时当同步。仅调整测试，未改运行时。
- Done right：修复后目标用例重复 30 轮、`CGO_ENABLED=0 go test -tags dev,lite ./...` 和 `go vet -tags dev,lite ./...` 通过；Go overlay 隔离删去 close 事件记录后，用例按预期因只收到 `message:ping` 而失败。基线 `9b5ffd96cdd156cfd12b170a6df02eff5aa0f5f1` + 本次测试工作树，Linux amd64 / Go 1.26.0，日志 `/tmp/songloft-520-followup/parent-{ci-failed,websocket-repeat,websocket-fixed,websocket-negative,tests-fixed,vet-fixed}.log`。最终提交与 CI 另按对应 SHA 核对。
- Seen 1× (2026-10-15)。状态：经验。

### DOCS-001：自动侧栏必须固定扫描根并显式排除依赖目录

- 范围：`docs/.vitepress/config.mts` 的自动侧栏及 LLM 文档索引。
- 证据：2026-10-15，基线 `8252cb762e8363283a860c3a091748a0aadb4b02` 的 `path: '.'` 从仓库根启动时混入子模块与依赖，运行中的 `/@siteData` 返回 7,497,742 字节；从 `docs` 构建也会因 `node_modules` 未被默认排除产生 `No matching file found for sidebar link`。
- 规则与修复：插件 1.7.0 用 `join(process.cwd(), path)`，不是 `resolve`，不能直接传绝对路径；用配置文件的 `import.meta.url` 定位 docs，再转为当前目录相对路径。递归仅使用显式 `ignoreList`，因此同时列出依赖、构建、静态资源及插件原有排除目录，不屏蔽告警。
- Done right：根目录执行 `node docs/node_modules/vitepress/bin/vitepress.js build docs`，缺失侧栏链接警告归零；在 `docs` 启动 dev 后站点数据降至 95,743 字节。Docker Chrome 实际点击开发版及构建产物的中英文侧栏、语言链接和移动菜单，采集到的 66 个侧栏链接经 HTTP 均返回 200。证据：`/tmp/songloft-sidebar-WVrz5I/` 中的构建日志、运行时数据、浏览器记录及截图。
- 边界：构建包体积警告仍存在；编辑配置触发插件热重启时遇到 MiniSearch 重复索引，冷启动验证正常，本次未修复热重启。Not run：单元测试和类型检查，本次采用构建及真实运行验证。
- Seen 1× (2026-10-15)。状态：经验；扫描范围修复在本次未提交工作树。

### RELEASE-001：跨仓库发布必须按「子仓库 tag 先推送、gitlink 后落地、父仓库最后」的顺序

- 范围：`scripts/release-all.sh`、三个仓库的 `bump-version.sh` 统一契约、父仓库 gitlink 提交。
- 规则：父仓库 bump 脚本要求干净工作树，因此两个子模块指针必须先用独立 commit 落地；gitlink commit 必须用 pathspec 限定（`git commit -m ... -- clients/player-flutter clients/player-lynx`），否则 staged/无关改动会被裹带。链式解析依赖「stdout 末行 = v<版本>、日志走 stderr」的固定契约。
- 证据：2026-10-15，基线 `9d008b8`。旧版三个脚本参数与行为各异（Flutter tag 冲突可覆盖、父仓库无预检），无法安全编排；统一为 Lynx 严格契约后由 `scripts/tests/release-all.test.mjs` 夹具（本地 bare remote + stub）锁定顺序、脏树中止、失败即停、dry-run 零写入与 gitlink 隔离；`scripts/tests/bump-version.test.mjs` 覆盖预检与 `--no-push` 本地路径。Lynx 既有 `pnpm run test:release` 77 项通过。
- Done right：真实仓库 `--dry-run` 验证三脚本计划输出与预检（脏子模块在调用任何发布脚本前被拦截）。推送 tag 触发各 CI 属发布动作，另行授权；本条不证明真实发布链路。
- 同日交互补证：`190c32c1768a88678edea3de5b1b94c40108c95d` 编排捕获 stdout，而 Lynx `0de993ff272ee29df96c8401b46df56256646438` 将计划/提示写到 stdout，空回车取消还退出 0，导致误跳过继续。旧实现下新增的 5 项 Lynx 流/取消回归和 9 项编排版本输出回归均失败；本次修复把 Lynx 提示移至 stderr、取消退出 1，并在编排端校验三个版本结果。主仓库 31 项脚本测试与 Lynx 81 项发布工具测试通过，PTY 在真实命令替换下验证回车中止与 yes 本地发布。日志 `/tmp/songloft-release-{all-before,lynx-before,parent-suite,lynx-suite}.log`、终端证据 `/tmp/songloft-release-terminal-result.json`；不增加同日 Seen。本次未运行真实发布。
- Seen 1× (2026-10-15)。状态：经验。

### RELEASE-002：更新日志必须以上一个已发布正式版为起点，不能只看 tag

- 范围：主仓库 Release 工作流的变更范围、`CHANGELOG.md` 与 GitHub Release 说明。
- 失败证据：2026-10-15，v2.13.2 的 [Release](https://github.com/songloft-org/songloft/actions/runs/38605138465) 在 Quality 失败后遗留 tag；v2.13.3 的 [成功发布](https://github.com/songloft-org/songloft/actions/runs/38693348336) 仍选择 v2.13.2 为起点，导致 v2.13.1..v2.13.2 的 66 条符合现有规则的提交全部漏记（另 5 条非规范提交被配置过滤）。代码已包含在 v2.13.3，遗漏发生在仓库日志与线上说明。
- 规则与修复：本次工作树通过分页 Releases API，仅从非 draft、非 prerelease 且已有发布时间的三段版本中选择当前历史可达的最高版本，排除当前 tag 与 HEAD 同 SHA 的 tag；API 失败直接中止，仅无适用正式版时回退首提交。把遗漏补入 v2.13.3，比较范围修正为 v2.13.1...v2.13.3，不把失败的 v2.13.2 写成已发布版本。
- Done right：基线 `c31806ad51483d7e3c67b6016ed3dd463ecef501` + 本次工作树，Linux amd64 / Node 22.17.1；7 项实际工作流步骤回归中旧实现失败 6 项，首项明确误选 v2.13.2；修复后 7 项及全套 38 项脚本测试通过，actionlint v1.7.12、Prettier 与 `git diff --check` 通过。真实只读查询对 v2.13.3 返回 v2.13.1，对 dev 返回 v2.13.3；提交集合核对确认 80 条、无重复、无遗漏。日志 `/tmp/songloft-changelog-{regression-before,regression-after,scripts,actionlint}.log`。
- Not run：完整后端测试、平台打包及远端工作流运行，本次仅修改发布脚本与文档，工作树尚未提交/推送。
- Seen 1× (2026-10-15)。状态：经验。

### RELEASE-003：生成 Swagger 时排除工作区内的演练副本

- 范围：后端 `make swagger` 和调用它的 `scripts/bump-version.sh`。
- 证据：2026-11-21，后端基线 `6899aaf`。`tmp/agent-*/` 下保留完整演练副本时，正式发版的 `swag init` 递归扫描并报 `cannot find models.ErrorResponse`。同一基线在隔离 checkout 中生成成功，继续发布为 `v2.13.13`（`57a9f6b`）。
- Done right：工作区内存在演练副本时，从干净 checkout 运行发版命令。使用 `swag init --exclude tmp -o <输出目录>` 在原工作区复核，生成的 `docs.go`、`swagger.json` 和 `swagger.yaml` 与发布 tag 逐字节一致。
- Seen 1× (2026-11-21)。状态：经验。

### BACKUP-001：备份版本升级须核对客户端双向校验

- 范围：歌单备份公共契约、Lynx Web 数据管理；主仓库基线 `2326b38`，Lynx `1de4735`。
- 证据：服务端 `BackupVersion = 2` 且接受 v1 / v2；Lynx `data-transfer.ts` 的 `validateBackup` 只接受 v1，同时用于导入文件与导出响应。Node 22.17.1 转译执行实际 `jsonMultipart` / `PlaylistBackupApi.exportBackup`，传输使用夹具：v1 两路通过，v2 两路均报 `invalid_json`。证据 `/tmp/songloft-doc-sync-backup-probe.{cjs,json}`，不是浏览器或真实服务端端到端验证。
- 规则与 Done right：更新备份格式须核对服务端导出 / 导入、客户端上传前及下载后校验；跨实例标签按名称映射，不能手改版本号。后续按用户要求允许 v1 / v2，旧代码的三项 v2 回归失败，修复后 28 项定向验证通过。实际 Web 下载的 v2 文件跨两个临时后端导入，标签 ID 从 1 映射为 2，歌曲与歌单引用正确；v1 成功，v3 上传前拒绝。证据 `/tmp/songloft-backup-v2/roundtrip.json`，完整检查见子仓库[验证记录](https://github.com/songloft-org/songloft-player-lynx/blob/main/docs/project/backup-v2.md)。
- Seen 1× (2026-11-15)。状态：兼容修复和真实浏览器验证完成，未提交或发布；同次后续验收不增加 Seen。

### LYNX-001：原生插件迁移必须验证完整 Web 回退链路

- 范围：Lynx SDK、工具链生成入口、服务端公共资源；主仓库基线 `4df1e97b3a7874d08d1d74ce799baa9295b512b4`。
- 证据：2026-11-15 媒体插件迁移中，原生/Web bundle 构建通过，但真实 Chromium 121 回退页因插件 `<base>`、相对 Worker 地址、缺失桥接模块及 COEP 下 srcdoc 初始化停滞而空白。去除回退页 COEP 的隔离对比能加载 bundle 并执行真实插件 API；记录见插件 `VERIFICATION.md`。
- 规则与 Done right：先安装桥接再加载绝对 bundle 地址；模块由公共资源端点提供，资源路径包含部署子路径，无版本桥接资源不得 immutable 缓存。原生 frame 和 HTML 回退分别验证渲染、真实 GET/POST 与持久化，不能仅依据编译通过。普通 WebView 保留 COEP；Lynx HTML 回退例外及隔离宿主跨源嵌入限制明确写入插件指南。
- Seen 1× (2026-11-15)。状态：本次工作树修复，未提交/发布；Flutter 真机及真实第三方账号导入/下载未验。

### BACKEND-001：父进程退出清理必须等待 HTTP listener 注册

- 范围：桌面 Bundle 子进程与 `internal/app.App.Start`。
- 证据：2026-11-18 源码审查发现，parent stdin EOF 可早于 `App.Start` 创建 `http.Server`；若退出 goroutine 先调用 `Shutdown`，它会关闭数据库，随后 `Start` 仍可能开始监听，留下不可用的孤儿服务。
- 规则与修复：父管道应在应用初始化前开始读取，但退出清理必须等 HTTP Server 注册 listener 并进入 `Accept` 后再执行。新增 `StartWithReady` 与 `readyListener` 将就绪信号放在 Server 已追踪 listener 的边界；通用 `Start` 保持原契约。
- Done right：本次 Go 源已 `gofmt`，可在源码中检查 EOF → ready callback → `Shutdown` 顺序。Not run：Go 测试、构建、宿主崩溃/启动竞态进程验收。
- Seen 1× (2026-11-18)。状态：经验，跨平台进程验证待最终验收。

### SSE 写入截止时间需要在每帧发送后清除

- 范围：Go SSE 响应，见 songloft-org/songloft#600，主仓库基线 `a0849e5`。
- 证据：2026-11-30，本地真实 HTTP 联调中，10 秒写入截止时间持续到 15 秒凭证复验。撤销令牌后返回时，HTTP/1.1 连接无法写出结束分块，客户端收到 `IncompleteRead`。
- 修复与 Done right：每帧写入并 Flush 后清除截止时间。重建 lite 后端，从永久访问 Token 建立 SSE，撤销后在下一次复验收到正常 EOF。
- Seen 1× (2026-11-30)。状态：已在本次工作树修复并复测。

### AUTH-002：跨服务器异步清理使用已发送请求的凭证

- 范围：Lynx 媒体设备会话和共享认证请求，songloft-org/songloft#600。
- 审查发现：服务器切换会先更新本地凭证，再更新 API 地址。旧注册成功响应可能在这段时间返回，使用全局凭证缓存会把新服务器的 Token 送往旧服务器。
- 修复与验证：切换开始时暂停绑定会话的请求，清理复用注册实际发出的认证头。回归用例在注册与刷新返回前切换服务器，分别验证清理目的地及新服务器凭证。
- Seen 1× (2026-11-30)。状态：本次工作树已修复。

## 条目格式

```text
## 稳定编号：一句话规则
范围：仓库/模块/平台
失败：owner/repo#编号、commit SHA、日期、行为与后果
修复：commit SHA、验证对象与实际结果
Done right：正确示例及证据；没有时写待补
Seen N× (YYYY-MM-DD, YYYY-MM-DD)
状态：经验 / 升级候选 / 已升级（规范位置）
```

### DOWNLOAD-001：自动下载必须用回填后的最新歌曲记录匹配格式

- 范围：JS 插件 `songs.setAutoDownload` / 缓存完成自动下载 / `internal/services.GetOrTranscode`，`feat/auto-download-convert-rules` 基线 `3829f98`。
- 证据：2026-12-02 真实 ffmpeg + SQLite 验证发现：缓存完成回调先回填 `song.Format=mov`，但 `TryAutoDownload` 仍用回填前快照匹配，只存音源 ID 的歌曲直接落成 `.mov`；转码排队耗尽回调 60s 后原格式文件已写出、写库同时超时，歌曲仍是 `remote`；`mp4→m4a` 被 `NormalizeFormat` 视为同格式，带视频轨的 `.mp4` 原样落盘。
- 修复：`Download` 读取最新歌曲记录后再匹配 `convert_rules`；转码与写库各自使用脱离回调期限的独立预算；请求 m4a 时用 ffprobe 实探真实视频轨并强制转码为纯音频；写库失败时删除本次写出的文件。
- Done right：`song_downloader_test.go` 用真实 ffmpeg/ffprobe + `:memory:` SQLite 覆盖首次回填、转码超时、旧插件省略 `convert_rules`、mp4→m4a 纯音频；首次回填与 mp4 用例在旧实现下分别落成 `.mov` / `.mp4`，修复后通过。
- 同日复核 #605 / #606：已有刷新任务时回填可以提前返回，规则应以缓存文件扩展名兜底。原生探测桥需输出帧数和帧率，以区分连续 MJPEG 与封面。显式 M4A 下载同时核对落盘扩展名、音频流和数据库视频标记，并发同名下载须独占创建目标后才能在失败时删除。
- Seen 1× (2026-12-02)。

### 长连接 HTTP 响应必须立即 Flush 并在 handler 返回前封口

- 证据：2026-12-25 插件流式响应（`req.createStream()`）首版只调 `WriteHeader` 不 Flush，客户端一直等不到响应头，`respond()` 后立即 Flush 后恢复。路由层未封口时，`GOWORK=off go test -race -count=5 -run TestResponseStreamHEADHasNoBody ./internal/jsplugin/` 复现 bridge goroutine 与 `net/http` `finishRequest` 竞争已归还 `sync.Pool` 的 writer。
- 修复：写响应头后立即 `Flush()`；路由层在 handler 返回前持锁封口（`seal`），已发出响应头时不再叠加错误响应；配额释放统一走原子摘除，避免 close/finish 并发双重扣减。
- Done right：`api_bridge_response_stream_test.go` 覆盖封口后拒绝晚到写入、`end()` 与断连并发 200 次配额恒为 0；集成测试覆盖 handler 抛错后不叠加错误体、客户端断开推 `onClose`。
- 响应头写出后 Go 停止 background read，客户端断开只能靠写失败感知；断开测试要持续写满发送缓冲（小数据量只会进内核缓冲区）。
- Seen 1× (2026-12-25)。

### 网络歌曲指定格式时同时验证首播和缓存回放

- [songloft-org/songloft#657](https://github.com/songloft-org/songloft/issues/657) 在 `7a58a96` 上复现。指定 MP3 首播返回了完整的 480,044 字节 WAV，单测只覆盖缓存命中会漏掉这条代理路径。
- 同一请求先用空缓存播放，再关闭上游重播并对比原音质字节。`TestColdRemoteMP3BeforeUpstreamEOF` 让上游等到首段 MP3 写出才发送最后 4096 字节，验证转码可以在下载完成前开始。`TestColdRemoteMP3Range` 用超出源文件长度的偏移验证 Range 针对输出流。
- 同一问题还要验证源文件已经是目标格式的情况。60 秒真实 MP3 在格式字段为空时，首播重编码为 2,400,000 字节，缓存回放只有 960,932 字节，续播偏移可能越界。修复后，`TestColdRemoteMP3Passthrough` 验证首播、缓存和 Range 的字节一致性，`TestColdRemoteMislabeledMP3Head` 验证伪 MP3 的 HEAD 与 GET。
- Seen 1× (2026-12-27)。
