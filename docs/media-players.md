# 媒体设备 API

Songloft 使用同一套接口公开 MIoT 小爱音箱、投放分组和 Lynx 本地播放器。Home Assistant 可以连接已部署的 Songloft 服务，包括 NAS 上的 Docker 实例。

## 版本与部署

使用包含本功能的 Songloft 后端。MIoT 需安装包含设备提供者的插件版本，Lynx 需使用带远程控制开关的客户端版本。功能首次发布前，可用登录或永久 Token 请求 `GET /api/v1/media-players` 确认后端是否支持，后端路由未提供时返回 `404`。MIoT 更新后需启用插件，Lynx 更新后仍需在每台设备上单独打开开关。此 API 面向社区集成作者，也适用于以容器运行的 Home Assistant。

## 启用设备

- MIoT 插件启用后，已勾选管理的独立音箱会出现。所有成员均受管理的投放分组对应一个实体，控制应用于整组。投放分组有成员被取消管理时，整个组从快照移除。禁用或卸载插件会移除它提供的设备。
- Lynx 在「设置 → 播放」打开「允许远程控制此播放器」。开关默认关闭，按客户端和所选服务器保存在本地。一个原生安装或一个浏览器配置对应一台设备。浏览器多个标签页共享设备，由当前播放的标签页接管。
- Lynx 挂起或断线后标记为不可用，恢复时沿用原 ID。浏览器可能要求先在页面交互才能远程恢复播放。在 Bundle 模式下，Home Assistant 必须能访问该客户端正在使用的 Songloft 实例。

## 接入 Home Assistant

在 Lynx「设置 → 永久访问 Token」创建集成专用凭证，也可按[永久访问 Token 指南](api_response.md)从 Flutter 或 API 创建。将 Songloft 地址（保留部署子路径）和 Token 分别保存为环境变量 `SONGLOFT_URL`、`SONGLOFT_TOKEN`。登录 Token 也支持这些设备端点。完整字段定义见[入库 Swagger](https://github.com/songloft-org/songloft/blob/main/docs/swagger.json)，开发版宿主也提供 `/swagger/index.html`。

以下示例需要 `curl` 和 `jq`。从列表选择实际要控制的设备 ID。SSE 命令会持续运行，可在另一个终端执行其他命令。

```sh
curl -fsS -H "Authorization: Bearer $SONGLOFT_TOKEN" \
  "$SONGLOFT_URL/api/v1/media-players" | jq -r '.devices[] | [.id,.name,.type] | @tsv'

DEVICE_ID='<device-id>'
curl -fsS -H "Authorization: Bearer $SONGLOFT_TOKEN" \
  "$SONGLOFT_URL/api/v1/media-players/$DEVICE_ID"

curl -fsS -X POST -H "Authorization: Bearer $SONGLOFT_TOKEN" \
  -H 'Content-Type: application/json' -d '{"action":"set_volume","volume":0.35}' \
  "$SONGLOFT_URL/api/v1/media-players/$DEVICE_ID/actions"

curl -fsSN -H "Authorization: Bearer $SONGLOFT_TOKEN" \
  "$SONGLOFT_URL/api/v1/media-players/events"
```

列表和 SSE 的完整快照示例

```json
{
  "devices": [
    {
      "id": "example-device-id",
      "name": "Lynx Web",
      "type": "client",
      "platform": "web",
      "available": true,
      "playback_state": "playing",
      "capabilities": ["next", "pause", "play", "previous", "set_volume", "stop"],
      "media": {
        "title": "Example song",
        "artist": "Example artist",
        "album": "Example album",
        "cover_url": "/api/v1/songs/42/cover"
      },
      "position": 12.5,
      "duration": 240,
      "position_updated_at": "2026-11-30T08:00:00Z",
      "playback_rate": 1,
      "volume": 0.35
    }
  ]
}
```


- 设备类型为 `speaker`、`group` 或 `client`。用 HA 集成实例和设备 `id` 组成实体唯一 ID。将 `capabilities` 映射为支持的动作，将 `available=false` 映射为不可用。根据全量快照处理已移除或注销的设备。
- `playback_state` 为 `idle`、`playing`、`paused` 或 `buffering`。位置和时长单位为秒，位置时间戳为 RFC 3339，音量为 0–1。未知值为 `null`，仅在播放时按 `playback_rate` 外推。
- 曲库封面路径拼接到配置的 Songloft 地址之后，保留部署子路径，由集成后端带 Token 读取。外部 HTTP(S) 封面直接读取，Songloft Token 只发往配置的 Songloft 实例。
- SSE 首帧和后续 `snapshot` 事件均携带全量 JSON。重连从新快照重新同步，无需保存游标。约每 15 秒发送心跳并检查凭证。撤销 Token 后已有连接会在下一次检查时关闭，新请求会收到 `401`。
- Lynx 的租约在最后一次续租后 45 秒过期，届时保留设备 ID 并标记不可用。显式关闭开关会在注销成功后从快照移除设备。断网时本地立即停止执行命令，并在恢复连接后发送注销。
- 动作为 `play`、`pause`、`stop`、`next`、`previous` 和 `set_volume`。`play` 恢复当前播放。仅调音量时传 `volume`。动作受理返回 `204`。无效参数为 `400`，设备已移除为 `404`，动作与能力或当前状态冲突为 `409`，设备不可用或确认超时为 `503`。浏览器限制可能要求用户先在页面交互，控制响应后通过状态确认是否已起播。超时或断线后先读快照确认结果，尤其是切歌动作。

## 插件提供者协议

插件在 `onInit` 中调用 `await songloft.mediaPlayers?.registerProvider()`。宿主使用两个保留路由，外部 HTTP 无法访问。

- `GET /_host/media-players/list` 返回同样的快照结构。插件提供类型 `speaker` 或 `group` 及稳定的插件内设备 ID，宿主生成第三方使用的 ID。
- `POST /_host/media-players/action` 传入插件内 `id`、`action` 和可选的 `volume`。插件重新验证管理状态和目标，返回 204、404、409 或 503。

## Lynx 注册协议

这些接口由 Lynx 使用，需要正常登录会话。开关状态和设备密钥由客户端保存。

1. `POST /api/v1/media-player-client/keys` 生成设备密钥 `key` 和本次运行的 `owner`。跨运行保留设备密钥。
2. `PUT /api/v1/media-player-client/registration` 携带当前开关的递增 `revision`，返回公开设备 ID 和租约。使用 `POST /api/v1/media-player-client/exchange` 续租、上报状态和等待命令。
3. 执行命令前通过 `POST /api/v1/media-player-client/command-claim` 验证命令 ID、租约和剩余有效期。需要异步准备播放资源时，在实际加载或起播前再次复核。结果在下一次 exchange 中确认。
4. 关闭开关时，`DELETE /api/v1/media-player-client/registration` 携带设备密钥和新版本，宿主拒绝更早的注册。传入匹配的租约可仅结束当前会话，保留离线设备。
