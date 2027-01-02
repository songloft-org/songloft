# Media player API

Open **Playback devices** from Home, the mini player or the full player in Lynx to choose this device, a DLNA renderer, or a speaker or group supplied by a plugin. Select an output before choosing music or transfer current playback. Speakers connected through a plugin can work without DLNA. See [Switch playback devices](https://songloft.hanxi.cc/en/player-lynx/playback-devices).

## Versions and deployment

Use Songloft server and Lynx 2.14.0 or later to start playback through a plugin. The smart speaker plugin supports this protocol from 2027.1.2.1. See [speaker setup](https://songloft.hanxi.cc/en/speaker-plugin/media-players). Check availability with an authenticated `GET /api/v1/media-players` using a login or permanent token. Older installations may offer transport controls only or return `404` if the route is absent.

DLNA devices discovered locally appear only on that client. The server API exposes plugin devices and registered Lynx players to controllers such as Lynx and Home Assistant. **You can choose an output with remote control turned off.** The switch lets other controllers operate this Lynx installation.

The picker shows local network devices as they respond. The player’s volume slider controls the selected output. Returning to local playback preserves the local volume. Android reads the current system media volume.

## Enable devices

- An enabled smart speaker plugin exposes standalone managed speakers. A playback group appears as one entity when all members are managed, and commands apply to the whole group. Unmanaging any group member removes the group from the snapshot. Disabling or uninstalling the plugin removes its devices.
- In Lynx, open **Settings → Playback → Allow remote control of this player**. The switch defaults to off and is stored locally for this client and server. Each native installation or browser profile has one device ID. Tabs in the same profile share the ID, and the tab that starts local playback can take over.
- A suspended or disconnected Lynx player becomes unavailable and keeps its ID when it reconnects. A browser may require local interaction before it can resume playback remotely. Home Assistant must be able to reach the active Songloft instance when using Bundle mode.

## Connect from Home Assistant

Create a dedicated credential in Lynx under **Settings → Permanent access tokens**. The [access token guide](api_response.md) also covers the API. Set `SONGLOFT_URL` to the server URL including its deployment prefix, and put the token in `SONGLOFT_TOKEN`. The media player endpoints also accept login access tokens. See the [Swagger specification](https://github.com/songloft-org/songloft/blob/main/docs/swagger.json) for all fields. Development builds also serve `/swagger/index.html`.

The examples use `curl` and `jq`. Select the ID of the player you intend to control. The SSE command runs continuously, so use a separate terminal for other commands.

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

Example full snapshot for the list endpoint and SSE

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

- Device types are `speaker`, `group`, `renderer` and `client`. Combine the HA config entry and device `id` into the entity unique ID. Map `capabilities` to supported actions and `available=false` to an unavailable entity. Reconcile deleted or unregistered players against the full snapshot.
- `playback_state` is `idle`, `playing`, `paused` or `buffering`. Position and duration are in seconds. Position timestamps use RFC 3339, volume ranges from 0 to 1, and unknown values are `null`. Extrapolate position using `playback_rate` while playing.
- Append library artwork paths to the configured Songloft URL, keeping the deployment prefix, and fetch them from the integration backend with its token. Fetch external HTTP(S) artwork directly. Send the Songloft token only to the configured Songloft instance.
- The first SSE event and subsequent `snapshot` events carry full JSON snapshots. Reconnect and reconcile against the new snapshot, with no cursor required. The server sends a heartbeat and checks the credential every 15 seconds. Revocation closes the stream at the next check, and new requests receive `401`.
- A Lynx lease expires 45 seconds after its last renewal. The device keeps its ID and becomes unavailable. Turning off the switch removes the device after successful unregistration. When offline, Lynx stops executing commands immediately and unregisters when connectivity returns.

## Start and control playback

Read the device first. Check `supported_sources` before starting playback and use `capabilities` for actions available right now. An idle speaker may accept new music while lacking the `play` action for resuming playback. Control-only devices omit `supported_sources`.

This example starts a temporary queue on an idle device. Substitute your library IDs and use a different `request_id` for each new request.

```sh
curl -fsS -X POST -H "Authorization: Bearer $SONGLOFT_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"request_id":"example-1","expected_session_id":"","source":{"type":"queue","song_ids":[42,73,42],"start_index":2},"position":12.5,"play_mode":"loop"}' \
  "$SONGLOFT_URL/api/v1/media-players/$DEVICE_ID/play"
```

- `POST /api/v1/media-players/{id}/play` accepts library references. Use `song` or `radio` with `song_id`, or `playlist` with `playlist_id` and an optional starting `song_id`. A temporary `queue` uses up to 2,000 `song_ids` and a zero-based `start_index`, preserving order and duplicates. Live streams cannot seek. The request body limit is 64 KiB.
- An empty `expected_session_id` requires an idle target. To replace existing playback, send the session ID from the last snapshot. Omitting the field skips this check. An accepted request returns `200` with `{"session_id":"s1","playback_state":"playing"}` or a state of `buffering`. Confirm playback from a snapshot. After a disconnect, retry with identical parameters and the same `request_id` (1–128 bytes). The server process caches receipts per device for two minutes.
- For devices with `queue_mode: "provider"` and `get_queue`, request `GET /api/v1/media-players/{id}/queue?session_id=s1&queue_revision=1&offset=0&limit=100`. Use the snapshot’s `session_id` and `queue.revision`. Each page contains `session_id`, `revision`, `total`, `current_index`, an optional `playlist_id`, and `items` with absolute indices. The default and maximum page size is 100.
- `POST /api/v1/media-players/{id}/actions` accepts an `action` of `play` (resume), `pause`, `stop`, `next`, `previous`, `set_volume` (`volume` from 0 to 1), `seek` (`position` in seconds), or `set_play_mode` (`play_mode` of `order`, `loop`, `single`, `random` or `singlePlay`). Include the current `session_id` when available. Jumping to an item requires the session, revision and index, for example `{"action":"play_at","session_id":"s1","queue_revision":1,"index":2}`. Accepted actions return `204`.
- Assign each control a unique query parameter, for example `POST /api/v1/media-players/{id}/actions?request_id=tap-42`. This prevents a second skip if the reply is lost. Retransmit the same ID, session and action parameters for the same tap. IDs are 1–128 bytes. Each server process keeps control receipts per device for two minutes, separately from playback receipts. Reusing an ID with different parameters returns `409`. If the ID is omitted or the server is older, check device state before acting again.

Invalid input returns `400`, invalid or insufficient credentials return `401` or `403`, and missing devices or resources return `404`. Busy devices, unsupported operations and stale sessions or revisions return `409`. Oversized requests or queues return `413`, unavailable devices return `503`, and plugin timeouts return `504`. Refresh the snapshot after a conflict or timeout to avoid skipping tracks twice. Browsers may require user interaction before playback.

## Plugin provider protocol

Use `@songloft/plugin-sdk` 2.35.0 or newer (2.35.1 recommended). Call `await registerMediaPlayerProvider(router, provider)` in `onInit`. See the [SDK example](https://songloft.hanxi.cc/en/plugin-toolchain/media-players). Registration needs no extra permissions. Declare the usual library and network permissions for the operations you use.

The SDK negotiates the protocol with `songloft.mediaPlayers?.registerProvider({ protocol_version: 2 })`. Only the host can invoke these reserved routes. Recheck device ownership, availability and the session for each request. Keep credentials and playback keys out of snapshots and errors.

| Callback | Reserved route | Responsibility |
| --- | --- | --- |
| `listDevices` | `GET /_host/media-players/list` | Supply a stable plugin-local ID, name, state and capabilities. The host generates the public ID |
| `control` | `POST /_host/media-players/action` | Receive the internal `id` and action parameters. Verify session and revision before acting |
| `play` | `POST /_host/media-players/play` | Resolve library IDs, recheck the target before replacing playback, and return a new session after taking ownership of the queue |
| `getQueue` | `POST /_host/media-players/queue` | Return a consistent page for the requested session, queue revision and range |

Call `songloft.mediaPlayers?.notifyChanged?.()` after playback, queue or device changes to request a fresh snapshot. Older plugins using `registerProvider()` without arguments can still expose discovery and basic transport controls.

## Lynx registration protocol

Lynx uses these endpoints with a signed-in session. The client stores its switch preference and device key locally.

1. `POST /api/v1/media-player-client/keys` generates a device `key` and an `owner` for the current run. Keep the device key across runs.
2. `PUT /api/v1/media-player-client/registration` includes the increasing `revision` of the switch and returns the public device ID and lease. Use `POST /api/v1/media-player-client/exchange` to renew the lease, report state and receive commands.
3. Before acting, use `POST /api/v1/media-player-client/command-claim` to check the command ID, lease and remaining lifetime. Recheck before loading or starting audio after any asynchronous playback preparation. Acknowledge the result in the next exchange.
4. When the switch is off, send the device key and new revision to `DELETE /api/v1/media-player-client/registration`. The host rejects older registrations. Provide the matching lease to end only that session and retain the offline device.
