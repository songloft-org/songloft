# 媒体设备 API

Lynx 首页、迷你播放器和完整播放器中的「播放设备」可以选择本机、DLNA 设备或插件提供的音箱与分组。可以先选设备再点播，也可以转移正在播放的内容。插件接入的设备无需支持 DLNA。操作步骤见[切换播放设备](https://songloft.hanxi.cc/player-lynx/playback-devices)。

## 版本与部署

要通过插件点播，请使用 Songloft 服务端和 Lynx 2.14.0 或更高版本。智能音箱插件从 2027.1.2.1 起支持此协议，详见[音箱配置](https://songloft.hanxi.cc/speaker-plugin/media-players)。用登录凭证或永久 Token 请求 `GET /api/v1/media-players` 检查支持情况。老版本仅可遥控已有播放，也可能因缺少路由而返回 `404`。

客户端自行发现的 DLNA 设备只在该客户端显示。服务端 API 提供插件设备和主动注册的 Lynx 播放器，供 Lynx、Home Assistant 等控制端使用。**选择输出设备无需打开远程控制开关**。开关决定其他控制端能否遥控这台 Lynx。

打开列表后，客户端会陆续显示发现的局域网设备。播放界面的音量滑杆控制选中的设备。切回本机时保留本机音量，Android 读取当时的系统媒体音量。

## 启用设备

- 启用智能音箱插件后，已勾选管理的独立音箱会出现。所有成员均受管理的投放分组对应一个实体，控制应用于整组。投放分组有成员被取消管理时，整个组从快照移除。禁用或卸载插件会移除它提供的设备。
- Lynx 在「设置 → 播放」打开「允许远程控制此播放器」。开关默认关闭，按客户端和所选服务器保存在本地。一个原生安装或一个浏览器配置对应一台设备。浏览器多个标签页共享设备，由当前播放的标签页接管。
- Lynx 挂起或断线后标记为不可用，恢复时沿用原 ID。浏览器可能要求先在页面交互才能远程恢复播放。在 Bundle 模式下，Home Assistant 必须能访问该客户端正在使用的 Songloft 实例。

## 接入 Home Assistant

在 Lynx「设置 → 永久访问 Token」创建集成专用凭证。将 Songloft 地址（保留部署子路径）和 Token 分别保存为环境变量 `SONGLOFT_URL`、`SONGLOFT_TOKEN`。登录 Token 也支持这些设备端点。完整字段定义见[入库 Swagger](https://github.com/songloft-org/songloft/blob/main/docs/swagger.json)，开发版宿主也提供 `/swagger/index.html`。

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

- 设备类型为 `speaker`、`group`、`renderer` 或 `client`。用 HA 集成实例和设备 `id` 组成实体唯一 ID。将 `capabilities` 映射为支持的动作，将 `available=false` 映射为不可用。根据全量快照处理已移除或注销的设备。
- `playback_state` 为 `idle`、`playing`、`paused` 或 `buffering`。位置和时长单位为秒，位置时间戳为 RFC 3339，音量为 0–1。未知值为 `null`，仅在播放时按 `playback_rate` 外推。
- 曲库封面路径拼接到配置的 Songloft 地址之后，保留部署子路径，由集成后端带 Token 读取。外部 HTTP(S) 封面直接读取，Songloft Token 只发往配置的 Songloft 实例。
- SSE 首帧和后续 `snapshot` 事件均携带全量 JSON。重连从新快照重新同步，无需保存游标。约每 15 秒发送心跳并检查凭证。撤销 Token 后已有连接会在下一次检查时关闭，新请求会收到 `401`。
- Lynx 的租约在最后一次续租后 45 秒过期，届时保留设备 ID 并标记不可用。显式关闭开关会在注销成功后从快照移除设备。断网时本地立即停止执行命令，并在恢复连接后发送注销。

## 点播与控制

先读取设备。按 `supported_sources` 判断能否发起点播，按 `capabilities` 显示当前可用动作。空闲设备可能支持点播却没有恢复播放的 `play` 动作。只有遥控能力的设备没有 `supported_sources`。

以下示例向空闲设备点播临时队列。请换成自己的曲库 ID，每次新点播使用不同的 `request_id`。

```sh
curl -fsS -X POST -H "Authorization: Bearer $SONGLOFT_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"request_id":"example-1","expected_session_id":"","source":{"type":"queue","song_ids":[42,73,42],"start_index":2},"position":12.5,"play_mode":"loop"}' \
  "$SONGLOFT_URL/api/v1/media-players/$DEVICE_ID/play"
```

- `POST /api/v1/media-players/{id}/play` 接收曲库引用。单曲和电台用 `song` 或 `radio` 加 `song_id`，歌单用 `playlist` 加 `playlist_id`，可用 `song_id` 指定起始曲目。临时队列用 `queue` 加最多 2000 个 `song_ids` 和从 0 开始的 `start_index`，保留顺序和重复项。直播不支持跳转。请求体上限 64 KiB。
- `expected_session_id` 传空字符串要求设备空闲，替换时传上次快照中的会话 ID，省略将跳过这项检查。受理后返回 `200` 和 `{"session_id":"s1","playback_state":"playing"}`，也可能处于 `buffering`。用快照确认最终状态。断线重试应沿用相同参数和 `request_id`（1–128 字节）。同一服务进程按设备缓存点播回执 2 分钟。
- 对声明 `queue_mode: "provider"` 和 `get_queue` 的设备，用 `GET /api/v1/media-players/{id}/queue?session_id=s1&queue_revision=1&offset=0&limit=100` 读取队列。会话取快照的 `session_id`，版本取 `queue.revision`。返回 `session_id`、`revision`、`total`、`current_index`、可选的 `playlist_id` 和带绝对索引的 `items`。每页默认及上限均为 100 项。
- `POST /api/v1/media-players/{id}/actions` 的 `action` 支持 `play`（恢复）、`pause`、`stop`、`next`、`previous`、`set_volume`（`volume` 为 0–1）、`seek`（`position` 为秒）和 `set_play_mode`（`play_mode` 为 `order`、`loop`、`single`、`random` 或 `singlePlay`）。建议携带当前 `session_id`。按位置选曲必须带会话、版本和索引，例如 `{"action":"play_at","session_id":"s1","queue_revision":1,"index":2}`。受理返回 `204`。
- 为避免响应丢失时重复切歌，建议每次控制都使用独立的查询参数，例如 `POST /api/v1/media-players/{id}/actions?request_id=tap-42`。重传同一次操作时保留请求 ID、会话和动作参数。ID 长度为 1–128 字节。同一服务进程按设备保留 2 分钟的控制回执，与点播回执分开。同一 ID 的动作参数不同会返回 `409`。未提供 ID 或使用旧版服务端时，请先确认设备状态再操作。

参数无效返回 `400`，凭证无效或权限不足返回 `401` 或 `403`，设备或资源不存在返回 `404`，设备忙、能力不匹配、会话或队列版本已变化返回 `409`，请求或队列过大返回 `413`，设备不可用返回 `503`，插件响应超时返回 `504`。发生冲突或超时后，先刷新快照，避免重复切歌。浏览器可能要求用户先在页面交互。

## 插件提供者协议

使用 `@songloft/plugin-sdk` 2.35.0 以上版本（推荐 2.35.1）。在 `onInit` 调用 `await registerMediaPlayerProvider(router, provider)`，具体实现见 [SDK 示例](https://songloft.hanxi.cc/plugin-toolchain/media-players)。无需新增注册权限，曲库和网络访问仍需声明相应权限。

SDK 通过 `songloft.mediaPlayers?.registerProvider({ protocol_version: 2 })` 协商协议。以下保留路由只允许宿主内部调用。所有请求都由插件重新检查设备归属、可用性和会话，快照和错误消息不得包含登录凭证或播放密钥。

| 插件回调 | 保留路由 | 职责 |
| --- | --- | --- |
| `listDevices` | `GET /_host/media-players/list` | 提供稳定的插件内 ID、设备名称、状态和能力。宿主生成公开 ID |
| `control` | `POST /_host/media-players/action` | 接收插件内 `id` 和动作参数，执行前复核会话与版本 |
| `play` | `POST /_host/media-players/play` | 根据曲库 ID 加载内容，替换前复核目标，接管队列后返回新会话 |
| `getQueue` | `POST /_host/media-players/queue` | 按会话、队列版本和页码范围返回一致的队列片段 |

播放、队列或设备状态变化后调用 `songloft.mediaPlayers?.notifyChanged?.()` 提醒宿主刷新快照。旧插件调用无参数的 `registerProvider()` 仍可提供列表和基础控制。

## Lynx 注册协议

这些接口由 Lynx 使用，需要正常登录会话。开关状态和设备密钥由客户端保存。

1. `POST /api/v1/media-player-client/keys` 生成设备密钥 `key` 和本次运行的 `owner`。跨运行保留设备密钥。
2. `PUT /api/v1/media-player-client/registration` 携带当前开关的递增 `revision`，返回公开设备 ID 和租约。使用 `POST /api/v1/media-player-client/exchange` 续租、上报状态和等待命令。
3. 执行命令前通过 `POST /api/v1/media-player-client/command-claim` 验证命令 ID、租约和剩余有效期。需要异步准备播放资源时，在实际加载或起播前再次复核。结果在下一次 exchange 中确认。
4. 关闭开关时，`DELETE /api/v1/media-player-client/registration` 携带设备密钥和新版本，宿主拒绝更早的注册。传入匹配的租约可仅结束当前会话，保留离线设备。
