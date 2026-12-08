# 歌单 API

本文档基于以下源文件编写：

- [internal/handlers/playlist.go](https://github.com/songloft-org/songloft/blob/main/internal/handlers/playlist.go) -- 歌单 CRUD、歌曲管理、排序、封面处理器
- [internal/handlers/backup.go](https://github.com/songloft-org/songloft/blob/main/internal/handlers/backup.go) -- 歌单备份导出与导入处理器
- [internal/app/routers.go](https://github.com/songloft-org/songloft/blob/main/internal/app/routers.go) -- 歌单路由注册（`/api/v1/playlists` 路由组）
- [internal/models/models.go](https://github.com/songloft-org/songloft/blob/main/internal/models/models.go) -- Playlist / BatchDeletePlaylistsRequest/Response 结构体
- [internal/models/backup.go](https://github.com/songloft-org/songloft/blob/main/internal/models/backup.go) -- BackupData / ImportResult 结构体

## 目录

1. [歌单 CRUD](#1-歌单-crud)
2. [歌单排序](#2-歌单排序)
3. [歌单内歌曲管理](#3-歌单内歌曲管理)
4. [歌单辅助操作](#4-歌单辅助操作)
5. [歌单备份与还原](#5-歌单备份与还原)

---

## 1. 歌单 CRUD

**章节来源**: `internal/handlers/playlist.go`、`internal/app/routers.go`

### GET /api/v1/playlists

获取歌单列表，支持按类型过滤和分页。

- **认证**: Bearer Token
- **查询参数**:

| 参数 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `type` | string | 否 | 歌单类型：`normal` / `radio` |
| `limit` | int | 否 | 每页数量，默认 20 |
| `offset` | int | 否 | 偏移量，默认 0 |

- **200**: `{"playlists": [Playlist], "total": 5, "limit": 20, "offset": 0}`
- **500**: 服务器错误

### POST /api/v1/playlists

创建新歌单。

- **认证**: Bearer Token
- **请求体**:

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `name` | string | 是 | 歌单名称 |
| `type` | string | 是 | 歌单类型：`normal` 或 `radio` |
| `description` | string | 否 | 歌单描述 |
| `cover_url` | string | 否 | 封面图片 URL |
| `request_id` | string | 否 | 创建请求标识，由 1 至 100 个字母、数字、下划线或连字符组成 |

- **201** 返回 `Playlist` 对象。响应丢失后，用相同的 `request_id` 和创建参数重试即可取回同一张歌单。
- **400** 请求数据错误。**409** 同名歌单已存在、请求标识已用于其他创建参数，或该请求创建的歌单已删除。**500** 创建失败。

### GET /api/v1/playlists/{id}

根据 ID 获取歌单详情。

- **认证**: Bearer Token
- **路径参数**: `id`（int，歌单 ID）
- **200**: 返回 `Playlist` 对象
- **400**: 无效 ID | **404**: 歌单不存在

### PUT /api/v1/playlists/{id}

更新歌单信息（不支持修改 `type`）。

- **认证**: Bearer Token
- **请求体**:

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `name` | string | 是 | 歌单名称 |
| `description` | string | 否 | 歌单描述 |
| `cover_path` | *string | 否 | 封面本地路径，传 null 不修改 |
| `cover_url` | *string | 否 | 封面 URL，传 null 不修改 |

- **200**: 返回更新后的 `Playlist`
- **400**: 请求数据错误 | **404**: 歌单不存在 | **409**: 同名冲突 | **500**: 更新失败

### DELETE /api/v1/playlists/{id}

删除歌单。

- **认证**: Bearer Token
- **路径参数**: `id`（int）
- **200**: `{"message": "歌单已删除"}`
- **400**: 无效 ID | **500**: 删除失败

### POST /api/v1/playlists/batch-delete

批量删除歌单。内置歌单（id=1 收藏、id=2 电台收藏，带 `built_in` 标签）会被自动跳过。

- **认证**: Bearer Token
- **请求体**: `{"ids": [1, 2, 3]}`（int64 数组，必填）
- **200**: `{"deleted": 3}`
- **400**: ID 列表为空 | **500**: 删除失败

---

## 2. 歌单排序

**章节来源**: `internal/handlers/playlist.go`

### PUT /api/v1/playlists/reorder

按传入的 ID 顺序重新排列歌单列表。

- **认证**: Bearer Token
- **请求体**: `{"playlist_ids": [3, 1, 2]}`（int64 数组，必填）
- **200**: `{"message": "歌单已重新排序"}`
- **400**: ID 列表为空 | **500**: 排序失败

### PUT /api/v1/playlists/{id}/pin

置顶/取消置顶歌单。置顶歌单在 `GET /playlists` 列表中始终排最前，多个置顶歌单按置顶时间倒序（最近置顶的排最前）。内置歌单（收藏、电台收藏）同样允许置顶，不做特殊限制。

- **认证**: Bearer Token
- **路径参数**: `id`（int，歌单 ID）
- **请求体**: `{"pinned": true}`（bool，必填）
- **200**: 返回更新后的 `Playlist` 对象（`pinned_at` 字段反映置顶状态）
- **400**: 无效的歌单ID或请求数据 | **404**: 歌单不存在 | **500**: 服务器错误

---

## 3. 歌单内歌曲管理

**章节来源**: `internal/handlers/playlist.go`、`internal/app/routers.go`

### GET /api/v1/playlists/{id}/songs

获取歌单中的歌曲列表，支持分页。

- **认证**: Bearer Token
- **路径参数**: `id`（int，歌单 ID）
- **查询参数**: `limit`（int，默认 20）、`offset`（int，默认 0）
- **200**:

```json
{
  "songs": [
    {
      "id": 1, "type": "local", "title": "夜曲",
      "artist": "周杰伦", "url": "/api/v1/songs/1/play",
      "cover_url": "/api/v1/songs/1/cover", "duration": 253.5
    }
  ],
  "total": 10, "limit": 20, "offset": 0
}
```

- **400**: 无效 ID | **500**: 获取失败

### POST /api/v1/playlists/{id}/songs

批量添加歌曲到歌单。已存在的歌曲自动跳过。普通歌单仅接受 `local`/`remote` 类型，电台歌单仅接受 `radio` 类型。

- **认证**: Bearer Token
- **路径参数**: `id`（int，歌单 ID）
- **请求体**: `{"song_ids": [1, 2, 3]}`（int64 数组，必填）
- **200**: `{"message": "歌曲已添加到歌单", "added": 3, "skipped": 1}`
- **400**: song_ids 为空 | **500**: 添加失败

### PUT /api/v1/playlists/{id}/songs/reorder

重新排序歌单中的歌曲。

- **认证**: Bearer Token
- **路径参数**: `id`（int，歌单 ID）
- **请求体**: `{"song_ids": [3, 1, 2]}`（int64 数组）
- **200**: `{"message": "歌单歌曲已重新排序"}`
- **400**: 请求数据错误 | **500**: 排序失败

### DELETE /api/v1/playlists/{id}/songs/{songId}

从歌单移除一首歌曲。

- **认证**: Bearer Token
- **路径参数**: `id`（int，歌单 ID）、`songId`（int，歌曲 ID）
- **200**: `{"message": "歌曲已从歌单移除"}`
- **400**: 无效 ID | **500**: 移除失败

---

## 4. 歌单辅助操作

**章节来源**: `internal/handlers/playlist.go`

### GET /api/v1/playlists/{id}/song-ids

返回歌单内全部歌曲 ID，顺序与 `GET /playlists/{id}/songs` 的默认顺序（`position` 升序）**严格一致**，不分页。形态与 `GET /songs/ids` 对齐。

用途：客户端需要知道「某首歌在歌单里排第几」时（如从播放历史里的某首歌接着往下播），用本端点拿到有序 ID 数组后取下标，即可直接作为 `/playlists/{id}/songs` 的 `offset` 使用，避免为此拉取全部歌曲对象。

- **认证**: Bearer Token
- **路径参数**: `id`（int）
- **200**: `{"ids": [1, 2, 3], "total": 3}`
- **400**: 无效 ID | **500**: 服务器错误

### POST /api/v1/playlists/{id}/touch

更新歌单的 `updated_at` 字段，作为**歌单级的粗粒度**「最后播放时间」。前端在播放歌单时调用，实现"最近播放"排序。

> 注意：`updated_at` 也会被改名 / 换封面等更新操作刷新，因此这个"最近播放"是被污染的。**歌曲级的精确播放历史**见 [播放历史 API](播放历史%20API.md)（`GET /play-history?context_type=playlist&context_key={id}`）。

- **认证**: Bearer Token
- **路径参数**: `id`（int）
- **200**: `{"message": "歌单播放时间已更新"}`
- **400**: 无效 ID | **500**: 更新失败

### POST /api/v1/playlists/{id}/cover

上传本地图片作为歌单封面（multipart/form-data）。

- **认证**: Bearer Token
- **路径参数**: `id`（int）
- **表单字段**: `file`（file，必填）
- **文件限制**: 最大 10MB
- **支持格式**: jpg、jpeg、png、gif、bmp、webp
- **200**: 返回更新后的 `Playlist` 对象
- **400**: 格式不支持或解析失败 | **500**: 上传失败

### GET /api/v1/playlists/{id}/cover

返回歌单封面图片。回退策略：本地封面文件 > 远程封面 URL 代理 > 按成员顺序选取的最多 20 个有封面元数据的候选（支持本地、远程及插件相对地址）。

- **认证**: Bearer Token
- **路径参数**: `id`（int）
- **200**: 图片二进制内容（`Content-Type` 按扩展名设置，`Cache-Control: public, max-age=31536000`）
- **404**: 封面不存在（歌单不存在或无任何封面来源）

---

## 5. 歌单备份与还原

**章节来源**: `internal/handlers/backup.go`、`internal/models/backup.go`

### GET /api/v1/playlists/export

导出所有歌单（含曲目关联）为 JSON 文件。响应头 `Content-Disposition` 触发浏览器下载，文件名格式 `songloft-backup-YYYYMMDD.json`。

- **认证**: Bearer Token
- **200**: BackupData JSON 文件

```json
{
  "version": 2,
  "exported_at": "2024-06-01T12:00:00Z",
  "playlists": [{
    "name": "我的最爱", "type": "normal", "description": "收藏", "labels": [],
    "songs": [
      {"type":"local", "title":"夜曲", "artist":"周杰伦", "album":"十一月的萧邦",
       "duration":253.5, "file_size":5043210, "file_path":"/music/夜曲.mp3", "relative_path":"夜曲.mp3", "format":"mp3"}
    ]
  }]
}
```

- **413** 导出超过配置的备份上限
- **500** 导出失败

v2 包含顶层 `tags` 定义与歌曲 / 歌单的 `tag_ids`，导入时按名称重映射引用。导入兼容 v1 / v2；此备份不导出续播位置。

当前 Lynx Web 的导入文件和导出响应均支持 v1 / v2，v2 标签定义与引用原样传输，由服务端按名称映射 ID。旧 Web 部署需更新客户端产物；不要手改备份版本号。详见 [Web 指南](../../player-lynx/web-deployment.md)。

### POST /api/v1/playlists/import

从 JSON 备份文件还原歌单（multipart/form-data）。已存在的歌单按名称合并，本地曲目先按原路径匹配。迁移目录后，可按曲库完整相对路径匹配，并核对文件大小和时长，时长差须小于 1 秒。

- **认证**: Bearer Token
- **表单字段**: `file`（file，必填，JSON 备份文件）
- **查询参数** `source_music_path` 可填写旧曲库根目录，沿用备份中 `file_path` 的路径写法。它用于从 `file_path` 提取完整相对路径，并优先于备份中的 `relative_path`。旧备份跨目录恢复时需要这一参数。
- **文件限制** 默认 256 MiB。设置后端环境变量 `SONGLOFT_PLAYLIST_BACKUP_MAX_MIB` 可调整导入和导出的共同上限。上传请求额外允许 1 MiB multipart 开销。
- **200**:

```json
{
  "playlists_created": 2,
  "playlists_merged": 1,
  "songs_created": 15,
  "songs_matched": 8,
  "songs_skipped": 3
}
```

| 字段 | 说明 |
|------|------|
| `playlists_created` | 新建的歌单数 |
| `playlists_merged` | 合并到已有歌单的数 |
| `songs_created` | 新创建的歌曲数 |
| `songs_matched` | 匹配到已有歌曲的数 |
| `songs_skipped` | 未能匹配的本地曲目数，加上已在目标歌单中的重复曲目数 |

- **400** 请求格式或备份文件无效
- **413** 备份或上传请求超过配置上限
- **500** 导入失败

## 当前源码补充接口

以下接口补齐旧版列表遗漏。请求字段、响应模型与副作用以对应 handler 和 Swagger 为准。

### PUT /api/v1/playlists/{id}/songs/move

移动歌单内歌曲位置。

| 参数 | 位置 | 类型 | 必填 |
| --- | --- | --- | --- |
| `id` | path | `integer` | true |
| `request` | body | `object` | true |

| 状态 | 响应类型 |
| --- | --- |
| 200 | `object` |
| 400 | `object` |
| 403 | `object` |
| 500 | `object` |
### POST /api/v1/playlists/{id}/songs/sort

服务端排序歌单内歌曲。

| 参数 | 位置 | 类型 | 必填 |
| --- | --- | --- | --- |
| `id` | path | `integer` | true |
| `request` | body | `object` | true |

| 状态 | 响应类型 |
| --- | --- |
| 200 | `object` |
| 400 | `object` |
| 403 | `object` |
| 500 | `object` |
### PUT /api/v1/playlists/{id}/sort

更新歌单视图排序偏好。

| 参数 | 位置 | 类型 | 必填 |
| --- | --- | --- | --- |
| `id` | path | `integer` | true |
| `request` | body | `object` | true |

| 状态 | 响应类型 |
| --- | --- |
| 200 | `object` |
| 400 | `object` |
| 500 | `object` |
### PUT /api/v1/playlists/{id}/visibility

设置歌单可见性。

| 参数 | 位置 | 类型 | 必填 |
| --- | --- | --- | --- |
| `id` | path | `integer` | true |
| `request` | body | `SetPlaylistVisibilityRequest` | true |

| 状态 | 响应类型 |
| --- | --- |
| 200 | `Playlist` |
| 400 | `object` |
| 404 | `object` |
| 500 | `object` |

## 共享标签与续播状态

以下端点均需认证。共享定义见[标签与主题 API](标签与主题%20API.md)，客户端行为见[歌单续播](../../playlist-resume.md)。

| 端点 | 行为 |
| --- | --- |
| `GET /api/v1/playlists/{id}/tags` | 返回共享自定义标签定义，不含系统标记 |
| `PUT /api/v1/playlists/{id}/tags` | 必填 `{"tag_ids":[1,2]}`，原子替换自定义标签，`[]` 清空，保留系统 labels |
| `GET /api/v1/playlists/{id}/playback-progress` | 返回 `song`、`position_ms`、`play_mode`、`completed`、`invalid`、`version`、`updated_at`；无记录时 version=0 |
| `PUT /api/v1/playlists/{id}/playback-progress` | `version` 加可选 `song_id`、`position_ms`、`play_mode`、`completed`；省略字段保留，旧版本返回 409 |
| `DELETE /api/v1/playlists/{id}/playback-progress` | 返回 204；清除位置、保留模式并递增版本 |
| `GET /api/v1/playlists/favorites/changes?cursor=…` | 收藏失效通知长轮询；首次或重启后返回 `changed=true`，否则最多等待 25 秒 |

进度仅支持普通歌单（电台返回 400），歌曲必须是当前成员；模式为 `order`、`loop`、`single`、`random`、`singlePlay`。歌单不存在返回 404，成员被移除时读取返回 `invalid=true`。更新歌单的 PUT 支持可选 `audiobook` 布尔值，内置歌单的元数据保护继续生效。

收藏 cursor 不透明，仅用于缓存失效，不是可重放事件日志。`changed=true` 时客户端刷新歌曲和电台收藏。
