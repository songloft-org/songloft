# 飞牛 fnOS 原生包

应用中心安装时选择存储卷。数据库、插件、封面和缓存写入该卷的 `$TRIM_PKGVAR`。曲库在飞牛应用设置中授权，再从 Songloft 曲库设置选择并扫描。应用中心负责启停和升级。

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

- `main` 和手动开发构建把两个未签名包发布到 [dev Release](https://github.com/songloft-org/songloft/releases/tag/dev) 的 Assets，同时保留该轮 Actions Artifacts。测试设备可手动安装，应用中心上架使用正式版签名包。
- 首次打正式 tag 之前，在 GitHub 仓库设置中创建 `fnos-release` Environment，部署限制只允许 `v*` tag，添加飞牛开发者 PEM 私钥 `FNOS_FPK_PRIVATE_KEY` 和证书 `FNOS_FPK_CERTIFICATE`。
- 正式 tag 构建并验证两种签名包。两个包随 GitHub Release 发布，并一起纳入 `checksums.txt`。应用中心上架使用开发者后台提交。

签名证书需由飞牛开发者平台签发。包名 `songloft-native` 应在提交上架前核对归属。 [飞牛签名说明](https://developer.fnnas.com/docs/quick-started/app-signing/)
