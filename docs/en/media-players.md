# Media player API

Songloft exposes smart speakers, playback groups and Lynx players through a common API. Home Assistant can connect to an existing Songloft server, including one running in Docker on a NAS.

## Versions and deployment

Use a Songloft backend build that includes this API, a smart speaker plugin build with the media player provider, and a Lynx build with the remote-control switch. Before the first release, check backend support with an authenticated `GET /api/v1/media-players`. A server without the route returns `404`. Enable the smart speaker plugin after updating it and opt in on each Lynx installation. The API is available to community integrations, including on container deployments of Home Assistant.

## Enable devices

- An enabled smart speaker plugin exposes standalone managed speakers. A playback group appears as one entity when all members are managed, and commands apply to the whole group. Unmanaging any group member removes the group from the snapshot. Disabling or uninstalling the plugin removes its devices.
- In Lynx, open **Settings → Playback → Allow remote control of this player**. The switch defaults to off and is stored locally for this client and server. Each native installation or browser profile has one device ID. Tabs in the same profile share the ID, and the tab that starts local playback can take over.
- A suspended or disconnected Lynx player becomes unavailable and keeps its ID when it reconnects. A browser may require local interaction before it can resume playback remotely. Home Assistant must be able to reach the active Songloft instance when using Bundle mode.

## Connect from Home Assistant

Create a dedicated credential in Lynx under **Settings → Permanent access tokens**. The [access token guide](api_response.md) also covers Flutter and the API. Set `SONGLOFT_URL` to the server URL including its deployment prefix, and put the token in `SONGLOFT_TOKEN`. The media player endpoints also accept login access tokens. See the [Swagger specification](https://github.com/songloft-org/songloft/blob/main/docs/swagger.json) for all fields. Development builds also serve `/swagger/index.html`.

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


- Device types are `speaker`, `group` and `client`. Combine the HA config entry and device `id` into the entity unique ID. Map `capabilities` to supported actions and `available=false` to an unavailable entity. Reconcile deleted or unregistered players against the full snapshot.
- `playback_state` is `idle`, `playing`, `paused` or `buffering`. Position and duration are in seconds. Position timestamps use RFC 3339, volume ranges from 0 to 1, and unknown values are `null`. Extrapolate position using `playback_rate` while playing.
- Append library artwork paths to the configured Songloft URL, keeping the deployment prefix, and fetch them from the integration backend with its token. Fetch external HTTP(S) artwork directly. Send the Songloft token only to the configured Songloft instance.
- The first SSE event and subsequent `snapshot` events carry full JSON snapshots. Reconnect and reconcile against the new snapshot, with no cursor required. The server sends a heartbeat and checks the credential every 15 seconds. Revocation closes the stream at the next check, and new requests receive `401`.
- A Lynx lease expires 45 seconds after its last renewal. The device keeps its ID and becomes unavailable. Turning off the switch removes the device after successful unregistration. When offline, Lynx stops executing commands immediately and unregisters when connectivity returns.
- Actions are `play`, `pause`, `stop`, `next`, `previous` and `set_volume`. `play` resumes existing playback. Supply `volume` only for `set_volume`. Accepted actions return `204`. Invalid input returns `400`, a removed device returns `404`, capability or state conflicts return `409`, and an unavailable device or acknowledgement timeout returns `503`. A browser may require interaction on the page. Check the playback state to confirm that playback started. After a timeout or dropped connection, check the snapshot before retrying, especially for track changes.

## Plugin provider protocol

A plugin calls `await songloft.mediaPlayers?.registerProvider()` during `onInit`. The host calls two reserved routes, which are inaccessible through the public plugin API.

- `GET /_host/media-players/list` returns the same snapshot shape. The plugin supplies a stable internal ID and the `speaker` or `group` type. The host constructs the public ID.
- `POST /_host/media-players/action` receives the internal `id`, `action` and optional `volume`. Verify that the target is still managed and return 204, 404, 409 or 503.

## Lynx registration protocol

Lynx uses these endpoints with a signed-in session. The client stores its switch preference and device key locally.

1. `POST /api/v1/media-player-client/keys` generates a device `key` and an `owner` for the current run. Keep the device key across runs.
2. `PUT /api/v1/media-player-client/registration` includes the increasing `revision` of the switch and returns the public device ID and lease. Use `POST /api/v1/media-player-client/exchange` to renew the lease, report state and receive commands.
3. Before acting, use `POST /api/v1/media-player-client/command-claim` to check the command ID, lease and remaining lifetime. Recheck before loading or starting audio after any asynchronous playback preparation. Acknowledge the result in the next exchange.
4. When the switch is off, send the device key and new revision to `DELETE /api/v1/media-player-client/registration`. The host rejects older registrations. Provide the matching lease to end only that session and retain the offline device.
