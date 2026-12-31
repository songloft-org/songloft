# 客户端架构

Lynx 客户端使用 ReactLynx 和 TypeScript。移动端与桌面端通过 HTTP API 访问 Go 后端。完整版服务器内嵌 Lynx Web，浏览器使用同源 API。

<a id="deployment-modes"></a>

## 部署模式

标准版连接独立服务器。Bundle 版可以切换到本地模式，移动端通过 gomobile 启动后端，桌面端启动随包提供的 Go 子进程。

<a id="platform-adaptation"></a>

## 平台与开发

- [Lynx 构建与运行](player-lynx/build-and-run.md)
- [客户端选择](clients.md)
- [Bundle](bundle-mode.md)
