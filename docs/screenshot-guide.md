# 截图更新指南

文档站首页、[完整截图一览](./screenshots.md)和中英文 README 共用 `docs/public/screenshots/` 下的 Lynx Web 截图。

## 准备示例服务

1. 从主仓库构建内置 Lynx Web 的完整版。前端构建使用当前检出的 `clients/player-lynx` 提交。

   ```bash
   make build-frontend-web-embedded
   make build-prod
   ./songloft -port 58191 -db /path/to/demo.db -music /path/to/demo-music
   ```

2. 在独立的示例服务里扫描带封面的音乐，保留几个有封面的普通歌单。选一个歌单用于详情和播放器截图，确认其第一首曲目可播放、带封面和同步歌词。将「设置 → 外观 → 主题」设为「跟随系统」。
3. 在 `docs/` 运行 `npm ci`。安装 Google Chrome 和支持 `libwebp` 的 FFmpeg。Chrome 环境需有简体中文字体。

## 生成截图

在 `docs/` 目录运行：

```bash
SL_URL=http://127.0.0.1:58191 SL_PLAYLIST=潮汐回声 npm run screenshots
```

- `SL_URL` 默认为 `http://localhost:58091`，可以包含部署子路径。脚本读取 `embedded-build.json` 核对实际提供的 Lynx Web 版本和提交。
- `SL_USER`、`SL_PASS` 默认为本地示例账号 `admin` / `admin`。
- `SL_PLAYLIST` 匹配歌单名称。省略时选中歌单列表里第一个带封面的歌单。
- `SL_SCREENSHOT_DIR` 可指定预览输出目录。默认输出到 `docs/public/screenshots/`。
- `SL_BROWSER_CDP` 可连接已有的 Chrome。也可以在 Docker 中直接启动无头 Chrome，由 Playwright 设置每个视口。

  ```bash
  docker run --rm --network host --tmpfs /tmp --entrypoint google-chrome \
    browserless/chrome:latest --headless=new --no-sandbox --disable-dev-shm-usage \
    --remote-debugging-port=9222 --user-data-dir=/tmp/songloft-chrome about:blank
  # 在另一个终端的 docs/ 目录运行
  SL_BROWSER_CDP=http://127.0.0.1:9222 SL_URL=http://127.0.0.1:58191 \
    SL_PLAYLIST=潮汐回声 npm run screenshots
  ```

脚本使用 Playwright 定位 Lynx Web 控件，通过界面登录、切换页面和播放歌曲。亮暗主题由独立的浏览器上下文驱动。脚本确认目标页面、封面加载和播放进度后才抓图，整组完成后写出 WebP。

## 检查产物

首页、歌曲库、歌单列表、歌单详情、沉浸式播放器和设置各有三种布局，每种布局都提供亮色和暗色，合计 36 张图。文件名为 `<页面>-<布局>[-dark].webp`。

| 布局 | 视口 | 设备像素比 | 输出 |
| --- | ---: | ---: | ---: |
| 桌面 | 1440 × 900 | 1.5 | 2160 × 1350 |
| 平板 | 820 × 1180 | 1.5 | 1230 × 1770 |
| 手机 | 390 × 844 | 2 | 780 × 1688 |

运行 `npm run docs:dev`，检查中英文首页的主题与首屏图片，以及完整截图页的原图链接。确认截图中的曲库、设置和播放器均为可公开的示例内容，再将生成的截图与中英文截图页的版本和提交说明一起更新。
