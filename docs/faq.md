# Songloft 常见问题解答 (FAQ)

## 关于项目

### Q: Songloft 收费吗？可以赞助 / 捐款吗？

A: **不收费，也不接受任何赞助或捐款。** Songloft 是纯粹出于兴趣与热爱开发的开源项目（为爱发电），永久免费：

- ✅ 没有任何收费功能、内购或会员，也没有任何广告或商业推广
- ✅ 官方不设任何收款渠道，不接受赞助 / 捐款
- ⚠️ **谨防诈骗**：官方渠道仅有 [GitHub 仓库](https://github.com/songloft-org/songloft)、[文档站](https://songloft.hanxi.cc)、[官方微信群](https://github.com/songloft-org/songloft/issues/2)、[Telegram 群](https://t.me/songloft_dev) 与 [Telegram 频道](https://t.me/songloft)。任何以 Songloft 名义收费、售卖付费版本、代部署收费或索要赞助的行为，都与本项目无关；即便在群内，我们也从不向任何人收取任何费用，请勿上当受骗。

## 安装与部署

### Q: 我应该如何下载 Songloft？

A:

- **后端服务器、Flutter Bundle 和 Lynx Bundle** · [最新正式版](https://github.com/songloft-org/songloft/releases/latest) · [dev](https://github.com/songloft-org/songloft/releases/tag/dev)。后端支持 Linux、macOS 和 Windows，提供二进制文件和 Docker 镜像。
- **Flutter 标准版** · [最新正式版](https://github.com/songloft-org/songloft-player-flutter/releases/latest) · [dev](https://github.com/songloft-org/songloft-player-flutter/releases/tag/dev)。
- **Lynx 标准版** · [最新正式版](https://github.com/songloft-org/songloft-player-lynx/releases/latest) · [dev](https://github.com/songloft-org/songloft-player-lynx/releases/tag/dev)。HarmonyOS 和 Web 产物也在同一发布页。

- **Electron 桌面客户端**：[Songloft Desktop Releases](https://github.com/songloft-org/songloft-desktop/releases/latest)，连接已有服务器。
- **TV 客户端**：[Songloft TV Releases](https://github.com/songloft-org/songloft-tv/releases/latest)，支持 Android 5.0+ 大屏设备。
- **Lynx 与 Bundle**：平台边界和下载入口见[客户端选择](clients.md)。

### Q: 支持哪些操作系统和架构？

A: 

**后端服务器**：
- **Linux**: x86_64、ARM64、ARMv7
- **macOS**: x86_64 (Intel)、ARM64 (Apple Silicon)
- **Windows**: x86_64、ARM64
- **Android（Termux）**：ARM64，Android 7.0 及以上。参见[发布包名清单](release-packages.md)。

**Flutter 客户端**：
- Android、iOS、macOS、Windows、Linux、Web（6 个平台）

<span id="docker-armv7-seccomp"></span>

### Q: ARMv7 / Armbian 上 Docker 启动报 `futexwakeup ... returned -1`、`SIGSEGV` 怎么办？

A: 旧版 Armbian / Debian 等 ARMv7（32 位）宿主机的 libseccomp 可能无法识别 `futex_time64` 等系统调用，导致容器在默认 seccomp 配置下启动崩溃，甚至执行 `-version` 也失败。遇到这些日志时，可按以下步骤排查，不能仅凭 `SIGSEGV` 就认定是这个原因。

**1. 查看宿主机环境**（以下命令在宿主机执行）：

```bash
uname -m
docker version
runc --version
```

重点查看 `runc --version` 输出中的 `libseccomp` 版本。Debian / Ubuntu 系统还可以执行 `dpkg-query -W libseccomp2` 和 `apt-cache policy libseccomp2`，查看已安装版本及软件源中的可用版本。

**2. 对照测试默认 seccomp 与临时关闭 seccomp**：

假设现有容器名为 `songloft`（其他名称请替换）。以下命令直接使用该容器的镜像 ID，无需下载镜像，也不挂载音乐或数据目录；每行是一条独立命令。

```bash
songloft_image_id=$(docker inspect --format '{{.Image}}' songloft)
docker run --rm --entrypoint /app/songloft "$songloft_image_id" -version
docker run --rm --security-opt seccomp=unconfined --entrypoint /app/songloft "$songloft_image_id" -version
```

如果默认配置下崩溃、临时关闭 seccomp 后正常输出版本，说明启动失败与 seccomp 限制有关，接下来检查宿主机 libseccomp、Docker / runc 及自定义 seccomp 规则。`seccomp=unconfined` 会关闭系统调用过滤，**仅用于临时定位，不建议作为长期运行配置**。

**3. 升级宿主机组件后，在默认 seccomp 下重新验证**：

优先通过当前发行版支持的软件源升级 libseccomp；旧版 Docker / runc 或自定义规则也可能需要更新。升级的是**宿主机组件**，仅更新 Songloft 镜像不能解决宿主机 libseccomp 过旧的问题。

[Issue #507](https://github.com/songloft-org/songloft/issues/507) 中，Debian 10（buster）ARMv7 宿主机使用 Docker 24.0.5、runc 1.1.8、libseccomp 2.3.3。其软件源已有 `libseccomp2 2.5.1-1~bpo10+1` 的 buster-backports 包，在宿主机以 root（或加 `sudo`）执行以下命令后恢复正常：

```bash
apt-get install libseccomp2/buster-backports
```

这条安装命令**仅适用于已配置相应软件源且该包可用的 Debian 10 环境**，不要照搬到其他发行版。2.5.1 是该案例验证成功的版本，不代表所有环境的最低版本要求。

升级后，先确认 `runc --version` 中的 libseccomp 版本也已更新，再执行上面默认 seccomp 下的 `-version` 命令。正常输出版本后，重启原有容器并检查启动日志（重启会短暂中断服务）：

```bash
docker restart songloft
docker logs --tail 50 songloft
```

该用户升级 libseccomp 到 2.5.1 后，同一个 Songloft v2.13.1 镜像在默认 seccomp 下通过版本检查，完整服务也成功启动，见[成功反馈](https://github.com/songloft-org/songloft/issues/507#issuecomment-6072549900)。

### Q: Docker 部署时容器无法访问音乐文件怎么办？

A: 确保使用绝对路径挂载卷：
```bash
docker run -d \
  -v /absolute/path/to/music:/app/music \
  -v /absolute/path/to/data:/app/data \
  songloft/songloft:latest
```

### Q: NAS 上的音乐文件夹不叫 `music`，为什么扫描为空？

A: 文件夹可以叫“音乐”或其他名称，关键是**实际存放歌曲的宿主机目录、容器挂载路径和 Songloft 音乐库根路径要对应**。NAS 的“允许访问文件夹”只是访问授权，还需要核对容器的目录映射。

官方 Docker 镜像默认扫描 `/app/music`。例如，歌曲实际存放在 `/vol1/1000/音乐`，Compose 应配置：

```yaml
volumes:
  - /vol1/1000/音乐:/app/music
  - /vol1/@appshare/songloft:/app/data
```

上面的宿主机路径仅为示例，请按实际目录替换。NAS 图形界面中，左侧选择真正存放歌曲的文件夹，右侧容器路径填写 `/app/music`；不需要重命名宿主机文件夹。

排查时依次确认：

1. 歌曲实际在“音乐”还是 `music` 文件夹中；两者是不同路径。
2. 该文件夹是否映射到 `/app/music`，而非仅获得访问授权或挂到 `/app/audiobook` 等其他位置。
3. 若曾修改音乐库根路径、设置 `MUSIC_DIR` 或 `-music`，应以当前生效路径为准。可用已认证的 `GET /api/v1/settings/music-path` 查看 `path`；Docker 中填写的是容器内路径。
4. “指定目录”只能选择当前音乐库根目录下面的子目录，不能切换到根目录之外。默认配置不会自动扫描其他挂载点；多个目录的配置见下方“如何配置多个音乐目录”。

修改挂载后按部署工具要求重新创建容器，再扫描本地音乐。若仍为空，请提供安装来源、目录映射、当前根路径和扫描日志，并遮盖敏感信息。

排查案例：[Issue #557](https://github.com/songloft-org/songloft/issues/557#issuecomment-6649882763) 的正文称歌曲在“音乐”，截图却映射了 `music`，并另挂载 `/app/audiobook`。这些信息提示应先核对路径；截至本次整理，尚无调整后扫描成功的反馈。

### Q: Docker 部署时定时任务时间不对（时区错误）怎么办？

A: 需要设置 `TZ` 环境变量指定时区：

```bash
docker run -d \
  -e TZ=Asia/Shanghai \
  -v /absolute/path/to/music:/app/music \
  -v /absolute/path/to/data:/app/data \
  songloft/songloft:latest
```

Docker Compose 中同样添加：
```yaml
environment:
  - TZ=Asia/Shanghai
```

### Q: 如何通过反向代理子路径部署（Sub Path）？

A: Songloft 支持通过 `-base-path` 参数或 `BASE_PATH` 环境变量配置子路径，适用于 Nginx 反向代理多服务合并到同一端口的场景。

**启动配置**：
```bash
# 命令行参数
./songloft -base-path /songloft

# 或环境变量
BASE_PATH=/songloft ./songloft

# Docker
docker run -d -e BASE_PATH=/songloft ...
```

**Nginx 配置示例**：
```nginx
# http context
limit_req_zone $binary_remote_addr zone=songloft_login:10m rate=10r/m;

# server context
location = /songloft/api/v1/auth/login {
    limit_req zone=songloft_login burst=10 nodelay;
    limit_req_status 429;
    proxy_pass http://127.0.0.1:58091;
    proxy_set_header Host $host;
}

location /songloft/ {
    proxy_pass http://127.0.0.1:58091;
    proxy_read_timeout 52w;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
}
```

配置后通过 `http://your-domain/songloft/` 即可访问。内置的 Lynx Web 会按部署子路径访问同源 API 和静态资源。

登录限流应配置在面向客户端的 Nginx 入口。上例中后端通过回环收到请求，并会豁免回环限流。若后端也能从公网直连，请用防火墙或端口绑定将公网访问限制在反代入口。前面还有 CDN 或其他代理时，按实际拓扑配置 Nginx 的可信地址，确保它使用访客 IP。

### Q: 迁移曲库目录后如何恢复歌单？

先扫描新曲库中的音乐文件，再从客户端的数据管理页导入歌单 JSON。导出时，曲库根目录内的独立本地曲目会记录完整相对路径。保留根目录下的原有目录结构，服务端就可以结合相对路径、文件大小和时长匹配曲目。

旧备份没有相对路径时，可调用 `POST /api/v1/playlists/import` 并通过 `source_music_path` 提供原曲库根目录，路径写法须与备份中的 `file_path` 一致。导入合并同名歌单，未匹配的本地曲目和目标歌单内已有的曲目计入跳过数。详见[歌单 API](repowiki/API%20接口参考/歌单%20API.md#post-apiv1playlistsimport)。

### Q: 如何调整歌单备份大小上限？

歌单备份的导入和导出共用 JSON 大小上限，默认 256 MiB。设定正整数环境变量 `SONGLOFT_PLAYLIST_BACKUP_MAX_MIB` 并重启服务可调整。大于上限时接口返回 413。反向代理需要允许对应的上传大小以及 multipart 封装开销，建议在备份导入路径单独设置请求体上限。

### Q: 完整版和精简版有什么区别？

A: 
- **完整版**（默认）：将 Lynx Web 前端嵌入到 Go 二进制中，访问后端地址即可直接使用 Web 界面
- **精简版**（`-tags lite`）：不包含前端，仅提供 API 服务，需要单独部署前端或使用客户端

## 配置与运行

### Q: 如何配置多个音乐目录？

A: Songloft 只支持设置一个音乐根目录，但扫描器**完整支持软链接**（符号链接），可以通过在根目录下创建软链接来聚合多个目录。

**Linux / macOS**：

```bash
# 假设音乐根目录为 /app/music（Docker 默认）或 ~/music
# 将其他目录通过软链接挂入根目录

ln -s /mnt/nas/music /app/music/nas-music
ln -s /home/user/downloads/music /app/music/downloads
```

扫描时会自动跟随软链接递归扫描，并检测循环链接防止死循环。

**Docker 部署**：直接挂载多个卷到音乐根目录的子目录即可，无需软链接：

```yaml
services:
  songloft:
    image: songloft/songloft:latest
    volumes:
      - /path/to/data:/app/data
      - /mnt/nas/music:/app/music/nas-music
      - /home/user/local-music:/app/music/local-music
```

**Windows**：使用 `mklink /D` 创建目录链接：

```cmd
mklink /D C:\music\nas-music \\NAS\music
```

> **注意**：排除目录（`exclude_dirs`）对所有子目录生效，包括通过软链接引入的目录。

### Q: 如何修改服务端口？

A: 有两种方式：
1. 使用命令行参数：`./songloft -port 8080`
2. 使用环境变量：`LISTEN_PORT=8080 ./songloft`

默认端口为 **58091**。命令行参数优先级高于环境变量。

### Q: 如何修改默认密码？

A: 默认账号密码为 `admin` / `admin`，建议修改。根据部署方式选择对应方法。

> **提示**：Docker 用户推荐通过环境变量 `ADMIN_PASSWORD` 设置密码，避免使用命令行参数方式（容易因旧进程未停止而不生效）。

**Docker 启动**：通过环境变量 `ADMIN_PASSWORD` 设置：
```bash
docker run -d \
  --name songloft \
  -p 58091:58091 \
  -v /path/to/music:/app/music \
  -v /path/to/data:/app/data \
  -e ADMIN_USERNAME=admin \
  -e ADMIN_PASSWORD=your_secure_password \
  songloft/songloft:latest
```

**Docker Compose 启动**：修改 `docker-compose.yml` 中的 `ADMIN_PASSWORD`：
```yaml
services:
  songloft:
    image: songloft/songloft:latest
    container_name: songloft
    restart: always
    ports:
      - "58091:58091"
    volumes:
      - /path/to/music:/app/music
      - /path/to/data:/app/data
    environment:
      - ADMIN_USERNAME=admin
      - ADMIN_PASSWORD=your_secure_password
      - LISTEN_PORT=58091
```

**命令行启动**：使用 `-password` 参数：
```bash
./songloft -password your_secure_password
```

**Windows 平台**：新建 `songloft.bat` 文件放到 `songloft.exe` 同目录，写入：
```bat
songloft.exe -password your_secure_password
```
然后双击 `songloft.bat` 启动（注意不是双击 `songloft.exe`）。

### Q: 支持哪些音乐文件格式？

A: 支持主流音频格式：**MP3、FLAC、WAV、APE、OGG、M4A、MP4、MOV、WMA、AIF/AIFF、DSF（DSD）** 等（MP4/MOV 为 ISO-BMFF/QuickTime 容器，按 M4A 同族处理）。

DSF 默认可扫描入库，支持读取内嵌标签和封面。已有部署升级后会自动将 `dsf` 补入扫描格式列表，重新扫描即可发现文件。原生客户端沿用 libmpv 播放；浏览器或不支持 DSD 的 DLNA 设备需显式请求服务端 ffmpeg 转码，例如 `GET /api/v1/songs/{id}/play?format=mp3`（也可用 `format=flac`，以设备兼容性为准）。当前 Web 客户端不会为 DSF 自动添加转码参数。DSF 暂不支持将标签、歌词或封面写回音频文件。

本地 `.dts` 文件默认可扫描入库，已有部署升级后重新扫描即可发现。扫描使用 ffprobe 提取时长等音频参数，标题缺省时使用文件名。播放默认转为 MP3，多声道会混为双声道。支持多声道 FLAC 的播放器可以显式请求 `GET /api/v1/songs/{id}/play?format=flac`。Docker 部署通过更新镜像取得支持 DTS 输入的 FFmpeg 和 ffprobe。

此外也支持扫描常见**视频容器**：**MKV、WEBM、AVI、TS**（连同带画面的 MP4/MOV）。扫描时后端会用 ffprobe 探测文件是否含真实视频轨并标记 `is_video`（内嵌封面图不算视频）。这类文件常见于电子书、网课等以"听"为主的音视频混合内容：

- 始终可播放其中的**音频轨**；
- 含画面的文件可**投屏到 DLNA 电视/盒子**观看画面（投屏时按真实容器类型声明 mime）；
- 也可在**应用内直接显示视频画面**：全平台（桌面 Windows/Linux、macOS、Android/iOS、Web）默认支持，视频不可用时回退为封面。

可通过数据库配置 `scan_config` 自定义支持的格式列表。

### Q: 如何查看当前版本？

A: 
- 命令行：`./songloft -help`（会打印版本信息）
- API: `curl http://localhost:58091/api/v1/version`

## 使用问题

### Q: 音乐文件无法播放怎么办？

A: 检查以下几点：
1. 确认音乐文件格式是否受支持
2. 确保音乐文件路径配置正确
3. 检查文件权限是否允许读取
4. 可选安装 `ffprobe` 以获取更完整的音频技术参数
5. 网络歌曲检查 URL 是否可访问

### Q: 电台（HLS 流）无法播放怎么办？

A: 部分电台源站有 Referer / User-Agent 防盗链，或在 Web 嵌入模式下受 CORS 限制，导致客户端直接拉流失败。可在客户端 **设置 → HLS 代理** 中打开该开关：

- 开启后，服务端会代拉并改写 `.m3u8`，代理切片 / key / init 段（包括播放列表实际引用的跨域 CDN 资源），缓解源站防盗链与浏览器跨域限制。源站自身不可达或需要额外鉴权时仍可能失败。
- 代理继续拦截私网地址，资源代理的私网白名单不作用于 HLS；服务重启后请重新打开流以获取新的代理链接。
- 代价：**所有切片走服务器带宽**，请留意流量成本；不需要时可关闭（默认关闭，此时电台 `.m3u8` 直接由客户端拉取源站）。

### Q: 没有 `.m3u8` 后缀的直播怎么播放？

添加或编辑电台，保留原始直播地址，将**电台播放模式**选为 **HLS**。需要看画面时同时开启**视频内容**。H.265（HEVC）画面由客户端解码，具体支持情况取决于设备和浏览器。

只想收听时选**仅音频**。服务端用 FFmpeg 从 HLS、TS 或 MP4 源提取第一条音轨，输出实时 MP3。对音视频复用在同一切片的源，服务端仍需下载包含视频的源切片。

### Q: 有声书如何继续上次收听？

A: 编辑普通歌单并开启「有声书」，随后用「继续收听」恢复上次歌曲、播放位置与该歌单的播放模式。直接点某首歌曲会从头播放。普通歌单也支持独立续播；电台歌单不支持。进度由同一服务实例共享，旧服务端仍可基本播放，详见[歌单续播与有声书](playlist-resume.md)。

### Q: 如何扫描音乐库？

A: 添加或修改音乐文件后，需要扫描才能在歌曲库中看到。可手动触发，也可在 **设置 → 扫描管理** 启用自动扫描并设置间隔；默认未启用自动扫描。在客户端的 **设置 → 扫描管理** 中点击扫描按钮（注意该按钮是长条形的，不是提示框）。扫描是异步执行的，可以通过进度接口查看状态，也可以取消正在进行的扫描。

### Q: Flutter 客户端如何连接后端？

在 Flutter 原生客户端的远程模式或独立部署的 Flutter Web 登录页，填入服务器地址（如 `http://192.168.1.100:58091`）。显式构建为嵌入模式的 Flutter Web 会自动访问同源 API。Flutter Bundle 还可直接启用[本地模式](bundle-mode.md)。

### Q: 在 Firefox 下 Flutter Web 的点击位置偏移怎么办？

A: 这是 **Flutter Web（CanvasKit 渲染引擎）在 Firefox 系浏览器下已知的点击命中测试（hit-test）坐标偏移问题**（参见 [flutter/flutter#182764](https://github.com/flutter/flutter/issues/182764)、[flutter/flutter#117531](https://github.com/flutter/flutter/issues/117531)），属于渲染引擎/浏览器层行为，非 Songloft 分辨率适配问题。典型现象：设置大项能切换、细项小控件点不到；JS 插件页面（原生 HTML）不受影响。

**解决与规避：**
- 优先使用 **Chromium 系浏览器**（Chrome / Edge / Chromium）访问 Web 端，可完全规避。
- 若必须用 Firefox，可尝试调整页面缩放比例（`Ctrl` + `+` / `-`）到能命中小控件的比例——偏移量随缩放变化，某些比例下坐标恰好对齐。

### Q: 如何安装和使用插件？

A: 
1. 在设置页面的 **插件管理** 中上传 `.jsplugin.zip` 格式的插件文件
2. 上传后插件自动解析 `plugin.json`、校验权限
3. 点击 **启用** 按钮激活插件（双层 SHA256 校验通过后注册子路由）
4. 启用的插件会在首页显示入口

### Q: macOS 上 Token 存储报错怎么办？

当前 Flutter 客户端通过 `SharedPreferences` 保存会话令牌。旧版客户端若提示 Keychain 错误，可升级 Flutter 客户端并重新登录。

### Q: 如何添加网络歌曲或网络电台？

A: 在客户端 **电台收藏** 歌单中点击添加按钮，输入电台流媒体地址（如 `.m3u`、`.pls` 或直接的音频流 URL）。网络歌曲可通过 JS 插件搜索添加到歌单中。目前不支持扫描本地 `.m3u` 文件自动导入电台。

### Q: TV 端如何使用？

A: TV 端推荐使用专门的 [songloft-tv](https://github.com/songloft-org/songloft-tv) 客户端，专为 Android TV 设计，支持遥控器操作。

## 升级与维护

### Q: 如何升级或更新 Songloft？

A: 
- **二进制部署**：下载最新版本替换旧文件，重启服务
- **Docker 部署**：可通过设置页面的 **升级管理** 在线检查和执行升级
- **Flutter 客户端**：设置页面会提示前端新版本，可跳转到 GitHub Releases 下载

数据库会在启动时自动迁移。升级前备份数据目录；升级异常时保留数据库，查看日志定位迁移或权限问题，必要时恢复匹配版本的备份。删除数据库不是常规升级或修复步骤。

### Q: 如何验证下载文件的完整性？

A: 每个 Release 都包含 `checksums.txt` 文件：
```bash
wget https://github.com/songloft-org/songloft/releases/latest/download/checksums.txt
sha256sum -c checksums.txt
```

## API 使用

### Q: 如何通过 API 获取访问令牌？

A: 
```bash
curl -X POST http://localhost:58091/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"your_password"}'
```

响应中包含 `access_token` 和 `refresh_token`。Access Token 用于日常 API 访问，Refresh Token 用于刷新过期的 Access Token。

### Q: 如何在 API 请求中使用 Token？

A: 在请求头中添加 Authorization：
```bash
curl -X GET http://localhost:58091/api/v1/songs \
  -H "Authorization: Bearer YOUR_ACCESS_TOKEN"
```

音乐文件、封面、歌词均通过歌曲 ID 端点访问，并以 `access_token` query 参数认证：
```
http://localhost:58091/api/v1/songs/{song_id}/play?access_token=YOUR_TOKEN
http://localhost:58091/api/v1/songs/{song_id}/cover?access_token=YOUR_TOKEN
http://localhost:58091/api/v1/songs/{song_id}/lyric?access_token=YOUR_TOKEN
```

> 旧版 `/music/*` 和 `/cover/*` Base62 编码路径已下线。

### Q: 如何查看 API 文档？

A: 使用开发模式启动（`make run`），访问 `http://localhost:58091/swagger/index.html` 查看交互式 Swagger 文档。生产环境不包含 Swagger。

## 系统要求

### Q: 必须安装 ffprobe 吗？

A: **不是必须的**。Songloft 使用纯 Go 库（`hanxi/tag`）提取音频元数据和封面，无需任何外部依赖。安装 `ffprobe` 后可以获取更精确的音频技术参数（时长、比特率、采样率）。Docker 镜像中已包含 ffprobe。

### Q: 开发环境需要什么？

A: 
- **后端开发**：Go 1.26+
- **Lynx Web**：默认嵌入前端使用 Node.js 22 和 pnpm 11.15.1
- **Flutter 客户端**：Flutter 3.41+ / Dart 3.7+
- **Android 构建**：需要先接受 SDK 许可证 `sdkmanager --licenses`

---

### Q: 本地 .lrc 歌词文件不显示 / 改了 .lrc 不生效怎么办？

A:
- 确认 `.lrc` 文件名与音频文件名一致（如 `song.mp3` 对应 `song.lrc`），大小写扩展名（`.LRC`/`.Lrc`）和 `song.mp3.lrc` 形式均已支持。
- 后放的 `.lrc` 文件在**下次扫描**时自动生效（不需要勾选「重新导入」）。
- 如需立刻生效，在播放页点「重新抓取歌词」（客户端会先清本地缓存再带 `refresh` 请求）。
- 若曾手动调整过时间轴（`manual` 歌词），旁挂 `.lrc` 不会覆盖手调版本——这是设计行为。
- 空文件（0 字节）的 `.lrc` 不会被识别为有效歌词。

---

## 获取帮助

- **GitHub Issues**: [https://github.com/songloft-org/songloft/issues](https://github.com/songloft-org/songloft/issues)
- **项目主页**: [https://github.com/songloft-org/songloft](https://github.com/songloft-org/songloft)
- **Flutter 客户端**: [https://github.com/songloft-org/songloft-player-flutter](https://github.com/songloft-org/songloft-player-flutter)
