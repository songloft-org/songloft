# 飞牛 fnOS 原生包

需要飞牛 fnOS 1.2.1200 或更高版本。安装时选择存储卷，在向导中设置 Songloft 管理员账号、密码和端口。端口默认是 `58091`，已被占用时可选用其他端口。安装后可在飞牛的「应用设置」中选择 Songloft 修改这些值。保存后，运行中的服务会重启，桌面入口使用新的端口。 [飞牛端口配置文档](https://developer.fnnas.com/docs/core-concepts/manifest/#端口)

在飞牛应用设置中授权音乐目录后，点桌面上的 Songloft 图标登录并选择曲库。已配置曲库时，图标直接打开播放器。需要更换曲库时，访问 `http://<NAS 地址>:<服务端口>/fnos/setup`。

从旧版原生包升级时，在升级向导补填服务设置。应用继续使用原存储卷的 `$TRIM_PKGVAR`，保留数据库、插件、封面和缓存。

## 本地打包

在仓库根目录执行以下命令。构建机需要 Python 3.12、`curl`、`readelf` 和 ImageMagick。将示例 `/path/to/work` 替换为工作目录。

```sh
make build-frontend-web-embedded
make build-cross GOOS=linux GOARCH=amd64 VERSION=2.13.15 OUTPUT=/path/to/work/songloft-linux-amd64
python3 integrations/fnos/build.py --arch amd64 --version 2.13.15 \
  --backend /path/to/work/songloft-linux-amd64 --output /path/to/work
python3 integrations/fnos/smoke.py /path/to/work/songloft-fnos-amd64.fpk
```

ARM64 将命令中的 `amd64` 换成 `arm64`，在 ARM64 Linux 上执行对应 FPK 的运行验证。两种包均内置同架构的静态 FFmpeg 和 FFprobe。

## GitHub 发布

- `main` 和手动开发构建把两个未签名包发布到 [dev Release](https://github.com/songloft-org/songloft/releases/tag/dev) 的 Assets，同时保留该轮 Actions Artifacts。FPK 版本号为 `0.0.<构建编号>`。
- `vX.Y.Z` 正式版也发布两个未签名包，FPK 版本号使用 `X.Y.Z`。测试设备可手动安装。正式版和 dev 的两个包均纳入对应 Release 的 `checksums.txt`。

提交飞牛应用中心时，使用 `build.py --signed` 构建签名包，并通过环境变量 `FNOS_FPK_PRIVATE_KEY` 和 `FNOS_FPK_CERTIFICATE` 提供飞牛开发者 PEM 私钥和证书。包名 `songloft-native` 应在提交上架前核对归属。 [飞牛签名说明](https://developer.fnnas.com/docs/quick-started/app-signing/)
