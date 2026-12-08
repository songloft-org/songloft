# Songloft FAQ

## About the Project

### Q: Does Songloft charge money? Can I sponsor / donate?

A: **No, it is free, and it does not accept any sponsorship or donations.** Songloft is an open-source project built purely out of passion (a labor of love) and is free forever:

- ✅ No paid features, in-app purchases, or subscriptions, and no ads or commercial promotion
- ✅ There is no payment channel at all; sponsorship / donations are not accepted
- ⚠️ **Beware of scams**: the only official channels are the [GitHub repository](https://github.com/songloft-org/songloft), the [docs site](https://songloft.hanxi.cc), the [official WeChat group](https://github.com/songloft-org/songloft/issues/2), the [Telegram group](https://t.me/songloft_dev), and the [Telegram channel](https://t.me/songloft). Anyone charging fees, selling "paid versions", offering paid deployment, or soliciting donations in Songloft's name is unrelated to this project; we never charge anyone, not even inside the group. Please stay alert to scams.

## Installation & Deployment

### Q: How should I download Songloft?

A:

- **Backend server, Flutter Bundle, and Lynx Bundle** · [Latest stable](https://github.com/songloft-org/songloft/releases/latest) · [dev](https://github.com/songloft-org/songloft/releases/tag/dev). The server supports Linux, macOS, and Windows and is available as binaries and Docker images.
- **Flutter Standard** · [Latest stable](https://github.com/songloft-org/songloft-player-flutter/releases/latest) · [dev](https://github.com/songloft-org/songloft-player-flutter/releases/tag/dev).
- **Lynx Standard** · [Latest stable](https://github.com/songloft-org/songloft-player-lynx/releases/latest) · [dev](https://github.com/songloft-org/songloft-player-lynx/releases/tag/dev). The same releases include HarmonyOS and Web packages.

- **Electron desktop client**: [Songloft Desktop Releases](https://github.com/songloft-org/songloft-desktop/releases/latest), connecting to an existing server.
- **TV client**: [Songloft TV Releases](https://github.com/songloft-org/songloft-tv/releases/latest), for Android 5.0+ large-screen devices.
- **Lynx and Bundle**: see [client selection](clients.md) for downloads and platform limits.

### Q: Which operating systems and architectures are supported?

A:

**Backend server**:
- **Linux**: x86_64, ARM64, ARMv7
- **macOS**: x86_64 (Intel), ARM64 (Apple Silicon)
- **Windows**: x86_64, ARM64
- **Android (Termux)**: ARM64, Android 7.0+. See the [release package list](release-packages.md).

**Flutter client**:
- Android, iOS, macOS, Windows, Linux, Web (6 platforms)

<span id="docker-armv7-seccomp"></span>

### Q: What if Docker on ARMv7 / Armbian fails to start with `futexwakeup ... returned -1` or `SIGSEGV`?

A: The host's libseccomp on older ARMv7 (32-bit) systems such as Armbian / Debian may not recognize system calls such as `futex_time64`. This can cause the container to crash under the default seccomp profile, even when running `-version`. If you see these logs, follow the steps below; `SIGSEGV` alone does not establish this cause.

**1. Check the host environment** (run the following commands on the host):

```bash
uname -m
docker version
runc --version
```

Check the `libseccomp` version in the output of `runc --version`. On Debian / Ubuntu, you can also run `dpkg-query -W libseccomp2` and `apt-cache policy libseccomp2` to check the installed version and versions available in your package repositories.

**2. Compare the default seccomp profile with seccomp temporarily disabled**:

These commands assume the existing container is named `songloft`; replace it if needed. They use that container's image ID directly, without downloading an image or mounting music or data directories. Each line is a separate command.

```bash
songloft_image_id=$(docker inspect --format '{{.Image}}' songloft)
docker run --rm --entrypoint /app/songloft "$songloft_image_id" -version
docker run --rm --security-opt seccomp=unconfined --entrypoint /app/songloft "$songloft_image_id" -version
```

If the default profile crashes but disabling seccomp prints the version successfully, the startup failure is related to seccomp restrictions. Next, check the host's libseccomp, Docker / runc, and any custom seccomp rules. `seccomp=unconfined` disables system call filtering; **use it only for temporary diagnosis, not as a permanent configuration**.

**3. Upgrade host components and verify again under the default seccomp profile**:

Prefer upgrading libseccomp through package repositories supported by your distribution. Older Docker / runc versions or custom rules may also need updating. These are **host components**; updating the Songloft image alone cannot fix an outdated host libseccomp.

In [Issue #507](https://github.com/songloft-org/songloft/issues/507), a Debian 10 (buster) ARMv7 host was running Docker 24.0.5, runc 1.1.8, and libseccomp 2.3.3. Its repositories already provided the buster-backports package `libseccomp2 2.5.1-1~bpo10+1`. Running the following command on the host as root (or with `sudo`) resolved the problem:

```bash
apt-get install libseccomp2/buster-backports
```

This installation command **only applies to Debian 10 environments with the appropriate repository configured and the package available**; do not copy it to other distributions. Version 2.5.1 was verified in this case and is not a universal minimum version requirement.

After upgrading, confirm that the libseccomp version shown by `runc --version` has also changed. Then repeat the `-version` command above using the default seccomp profile. If it prints the version successfully, restart the original container and check the startup logs (restarting briefly interrupts the service):

```bash
docker restart songloft
docker logs --tail 50 songloft
```

After upgrading libseccomp to 2.5.1, the same Songloft v2.13.1 image passed the version check under the default seccomp profile, and the full service started successfully. See the [success report](https://github.com/songloft-org/songloft/issues/507#issuecomment-6072549900).

### Q: What should I do if the container can't access music files during Docker deployment?

A: Make sure you mount volumes using absolute paths:
```bash
docker run -d \
  -v /absolute/path/to/music:/app/music \
  -v /absolute/path/to/data:/app/data \
  songloft/songloft:latest
```

### Q: Why is scanning empty when my NAS music folder is not named `music`?

A: The folder may be named “音乐” or anything else. **The host folder containing the songs, its container mount, and Songloft's music root must correspond.** Granting folder access in the NAS UI does not by itself establish the container's directory mapping.

The official Docker image scans `/app/music` by default. For example, if your songs are stored in `/vol1/1000/音乐`, configure Compose as follows:

```yaml
volumes:
  - /vol1/1000/音乐:/app/music
  - /vol1/@appshare/songloft:/app/data
```

These host paths are examples; replace them with your actual directories. In a NAS graphical interface, select the folder containing the songs on the host side and enter `/app/music` as the container path. You do not need to rename the host folder.

Check the following in order:

1. Whether the songs are actually in “音乐” or `music`; these are different paths.
2. Whether that folder is mounted at `/app/music`, rather than merely granted access or mounted elsewhere, such as `/app/audiobook`.
3. If you changed the music root or set `MUSIC_DIR` or `-music`, use the effective path. An authenticated `GET /api/v1/settings/music-path` returns it in `path`; Docker uses the container path.
4. “Specify directories” only selects subdirectories of the current music root. It cannot switch outside that root. Other mount points are not scanned automatically with the default configuration; see “How do I configure multiple music directories?” below.

After changing mounts, recreate the container as required by your deployment tool, then scan local music again. If scanning is still empty, provide the installation source, directory mappings, effective music root, and scan logs, with sensitive information redacted.

Troubleshooting example: In [Issue #557](https://github.com/songloft-org/songloft/issues/557#issuecomment-6649882763), the report says songs are in “音乐”, while the screenshot maps `music` and separately mounts `/app/audiobook`. This discrepancy calls for checking the paths first; no successful scan after adjustment has been reported at the time of writing.

### Q: What should I do if scheduled task times are wrong (incorrect timezone) during Docker deployment?

A: You need to set the `TZ` environment variable to specify the timezone:

```bash
docker run -d \
  -e TZ=Asia/Shanghai \
  -v /absolute/path/to/music:/app/music \
  -v /absolute/path/to/data:/app/data \
  songloft/songloft:latest
```

Add it in Docker Compose as well:
```yaml
environment:
  - TZ=Asia/Shanghai
```

### Q: How do I deploy under a sub path via a reverse proxy?

A: Songloft supports configuring a sub path via the `-base-path` argument or the `BASE_PATH` environment variable. This is useful when consolidating multiple services onto the same port behind an Nginx reverse proxy.

**Startup configuration**:
```bash
# Command-line argument
./songloft -base-path /songloft

# Or environment variable
BASE_PATH=/songloft ./songloft

# Docker
docker run -d -e BASE_PATH=/songloft ...
```

**Nginx configuration example**:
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

Once configured, you can access it at `http://your-domain/songloft/`. The bundled Lynx Web UI uses the deployment subpath for same-origin API and asset requests.

Apply login rate limiting at the client-facing Nginx entry point. In this example, the backend sees a loopback peer and exempts it from its own limiter. Use a firewall or port binding to keep direct backend access off the public network. When another proxy or CDN is in front of Nginx, configure trusted addresses there so the limit uses the visitor IP.

### Q: How do I restore playlists after moving the music library?

Scan the files in the new library first, then import the playlist JSON in your client’s data settings. Standalone local tracks exported from within the library root carry their full relative paths. Keep the directory structure under the root so the server can match tracks by relative path, file size and duration.

For older backups without relative paths, submit the original library root as `source_music_path` to `POST /api/v1/playlists/import`. Use the same path style as `file_path` in the backup. Import merges playlists with the same name and reports unmatched local tracks and entries already in the target playlist in the skipped count. See the [playlist API](repowiki/API%20接口参考/歌单%20API.md#post-apiv1playlistsimport).

### Q: How do I change the playlist backup size limit?

Playlist backup import and export share a JSON size limit of 256 MiB by default. Set the positive integer environment variable `SONGLOFT_PLAYLIST_BACKUP_MAX_MIB` and restart the server to adjust it. An oversized backup receives HTTP 413. Allow the corresponding upload size and multipart overhead at any reverse proxy, preferably on the backup import path.

### Q: What's the difference between the full version and the lite version?

A:
- **Full version** (default): Embeds the Lynx Web frontend into the Go binary, so you can use the web interface directly by visiting the backend address.
- **Lite version** (`-tags lite`): Does not include the frontend and provides only the API service. You need to deploy the frontend separately or use a client.

## Configuration & Running

### Q: How do I configure multiple music directories?

A: Songloft only supports setting a single music root directory, but the scanner **fully supports symlinks** (symbolic links), so you can aggregate multiple directories by creating symlinks under the root directory.

**Linux / macOS**:

```bash
# Assume the music root is /app/music (Docker default) or ~/music
# Mount other directories into the root via symlinks

ln -s /mnt/nas/music /app/music/nas-music
ln -s /home/user/downloads/music /app/music/downloads
```

The scanner automatically follows symlinks and scans recursively, and detects circular links to prevent infinite loops.

**Docker deployment**: Simply mount multiple volumes to subdirectories of the music root — no symlinks needed:

```yaml
services:
  songloft:
    image: songloft/songloft:latest
    volumes:
      - /path/to/data:/app/data
      - /mnt/nas/music:/app/music/nas-music
      - /home/user/local-music:/app/music/local-music
```

**Windows**: Use `mklink /D` to create a directory link:

```cmd
mklink /D C:\music\nas-music \\NAS\music
```

> **Note**: Excluded directories (`exclude_dirs`) apply to all subdirectories, including those brought in via symlinks.

### Q: How do I change the server port?

A: There are two ways:
1. Use a command-line argument: `./songloft -port 8080`
2. Use an environment variable: `LISTEN_PORT=8080 ./songloft`

The default port is **58091**. Command-line arguments take precedence over environment variables.

### Q: How do I change the default password?

A: The default account and password are `admin` / `admin`, and changing them is recommended. Choose the method that matches your deployment.

> **Tip**: Docker users are recommended to set the password via the `ADMIN_PASSWORD` environment variable, and avoid the command-line argument approach (which can fail to take effect because an old process wasn't stopped).

**Docker startup**: Set it via the `ADMIN_PASSWORD` environment variable:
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

**Docker Compose startup**: Modify `ADMIN_PASSWORD` in `docker-compose.yml`:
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

**Command-line startup**: Use the `-password` argument:
```bash
./songloft -password your_secure_password
```

**Windows**: Create a `songloft.bat` file in the same directory as `songloft.exe`, with the content:
```bat
songloft.exe -password your_secure_password
```
Then double-click `songloft.bat` to start (note: not `songloft.exe`).

### Q: Which music file formats are supported?

A: Mainstream audio formats are supported: **MP3, FLAC, WAV, APE, OGG, M4A, MP4, MOV, WMA, AIF/AIFF, DSF (DSD)**, and more (MP4/MOV are ISO-BMFF/QuickTime containers handled the same as the M4A family).

DSF files are scanned by default, including embedded tags and cover art. Upgrading an existing deployment automatically adds `dsf` to the scan format list; rescan to discover the files. Native clients use the existing libmpv playback path; browsers or DLNA devices without DSD support must explicitly request server-side ffmpeg transcoding, for example `GET /api/v1/songs/{id}/play?format=mp3` (`format=flac` is also available, depending on device compatibility). The current Web client does not automatically add a transcoding parameter for DSF. Writing tags, lyrics, or cover art back to DSF files is currently unsupported.

Local `.dts` files are scanned by default. Rescan after upgrading to discover them. Scanning uses ffprobe to read duration and other audio properties and falls back to the filename for the title. Playback uses MP3 by default, downmixing multichannel audio to stereo. Players that support multichannel FLAC can request `GET /api/v1/songs/{id}/play?format=flac`. Update the Docker image to get FFmpeg and ffprobe with DTS input support.

Common **video containers** are also scanned: **MKV, WEBM, AVI, TS** (along with MP4/MOV that carry a picture). During scanning the backend uses ffprobe to detect whether a file has a real video track and marks it as `is_video` (an embedded cover image does not count as video). Such files are common in audiobooks, online courses, and other listening-focused mixed audio/video content:

- The **audio track** can always be played;
- Files with a picture can be **cast to a DLNA TV / box** to watch the video (the real container MIME is declared when casting);
- The **video picture can also be shown in-app**: enabled by default on all platforms (desktop Windows/Linux, macOS, Android/iOS, Web), falling back to the cover when video is unavailable.

You can customize the list of supported formats via the `scan_config` database configuration.

### Q: How do I check the current version?

A:
- Command line: `./songloft -help` (prints version information)
- API: `curl http://localhost:58091/api/v1/version`

## Usage Questions

### Q: What should I do if a music file won't play?

A: Check the following:
1. Confirm the music file format is supported
2. Make sure the music file path is configured correctly
3. Check that file permissions allow reading
4. Optionally install `ffprobe` to obtain more complete audio technical parameters
5. For network songs, check that the URL is accessible

### Q: What should I do if a radio station (HLS stream) won't play?

A: Some radio source sites use Referer / User-Agent hotlink protection, or are blocked by CORS in Web embedded mode, causing the client's direct stream pull to fail. Turn on the switch under **Settings → HLS Proxy** in the client:

- When enabled, the server fetches and rewrites `.m3u8` and proxies segments / keys / init segments, including cross-origin CDN resources actually referenced by the playlist. This helps with hotlink protection and browser CORS; unreachable sources or additional source authentication can still cause failures.
- Private addresses remain blocked, and the resource proxy private allowlist does not apply to HLS. Reopen the stream after a server restart to obtain fresh proxy links.
- Trade-off: **all segments go through the server's bandwidth**, so mind the traffic cost. Turn it off when not needed (it's off by default, in which case the radio `.m3u8` is pulled directly from the source by the client).

### Q: How do I play a live stream with no `.m3u8` suffix?

When adding or editing a radio station, keep the original stream URL and select **HLS** under **Radio playback mode**. Enable **Video content** to see the picture. The client decodes H.265 (HEVC), so support depends on the device and browser.

Choose **Audio only** to listen. The server uses FFmpeg to extract the first audio track from HLS, TS, or MP4 and streams it as MP3. If the source multiplexes audio and video in the same segments, the server still downloads those segments.

### Q: How do I resume an audiobook?

A: Enable **Audiobook** while editing a normal playlist, then use **Continue listening** to restore its track, position and playback mode. Tapping a track directly starts it from zero. Other normal playlists also keep independent resume state; radio playlists do not. State is shared within the server instance, and basic playback still works with older servers. See [Playlist resume and audiobooks](playlist-resume.md).

### Q: How do I scan the music library?

A: After adding or modifying music files, scan them before they appear in the library. You can scan manually or enable automatic scanning with an interval in **Settings → Scan Management**; automatic scanning is disabled by default. In the client, go to **Settings → Scan Management** and click the scan button (note: it's a long bar-shaped button, not a dialog). Scanning runs asynchronously; you can check the status via the progress endpoint, and you can also cancel an in-progress scan.

### Q: How does the Flutter client connect to the backend?

Enter the server address (for example, `http://192.168.1.100:58091`) on the sign-in page of a native Flutter client in remote mode or a standalone Flutter Web instance. A Flutter Web build explicitly built in embedded mode uses the same-origin API. Flutter Bundle also supports [local mode](bundle-mode.md).

### Q: What should I do if clicks are offset in Flutter Web on Firefox?

A: This is a **known click hit-test coordinate offset issue with Flutter Web (the CanvasKit rendering engine) on Firefox-family browsers** (see [flutter/flutter#182764](https://github.com/flutter/flutter/issues/182764), [flutter/flutter#117531](https://github.com/flutter/flutter/issues/117531)). It is rendering-engine/browser-layer behavior, not a Songloft resolution-adaptation problem. Typical symptoms: large settings items can be toggled but small controls can't be hit; JS plugin pages (native HTML) are unaffected.

**Fix and workarounds:**
- Prefer a **Chromium-based browser** (Chrome / Edge / Chromium) for the Web client to avoid the issue entirely.
- If you must use Firefox, try adjusting the page zoom level (`Ctrl` + `+` / `-`) until small controls become clickable — the offset varies with zoom, so at some levels the coordinates align.

### Q: How do I install and use plugins?

A:
1. In **Plugin Management** on the settings page, upload a plugin file in `.jsplugin.zip` format
2. After upload, the plugin automatically parses `plugin.json` and verifies permissions
3. Click the **Enable** button to activate the plugin (a subroute is registered after the two-layer SHA256 verification passes)
4. Enabled plugins show an entry on the home page

### Q: What should I do if I get a Token storage error on macOS?

Current Flutter builds store session tokens in `SharedPreferences`. If you're running an older build that reports a Keychain error, update the Flutter client and sign in again.

### Q: How do I add network songs or internet radio?

A: In the **Radio Favorites** playlist in the client, click the add button and enter the radio streaming address (e.g., `.m3u`, `.pls`, or a direct audio stream URL). Network songs can be searched and added to playlists via JS plugins. Scanning local `.m3u` files to automatically import radio stations is not currently supported.

### Q: How do I use Songloft on TV?

A: For TV, we recommend the dedicated [songloft-tv](https://github.com/songloft-org/songloft-tv) client, designed specifically for Android TV with remote control support.

## Upgrades & Maintenance

### Q: How do I upgrade or update Songloft?

A:
- **Binary deployment**: Download the latest version, replace the old file, and restart the service
- **Docker deployment**: You can check for and perform upgrades online via **Upgrade Management** on the settings page
- **Flutter client**: The settings page notifies you of new frontend versions, with a link to download from GitHub Releases

The database migrates automatically at startup. Back up the data directory before upgrading. If an upgrade fails, keep the database and inspect migration or permission logs; restore a backup compatible with the selected version when needed. Deleting the database is not a routine upgrade or repair step.

### Q: How do I verify the integrity of downloaded files?

A: Every Release includes a `checksums.txt` file:
```bash
wget https://github.com/songloft-org/songloft/releases/latest/download/checksums.txt
sha256sum -c checksums.txt
```

## API Usage

### Q: How do I obtain an access token via the API?

A:
```bash
curl -X POST http://localhost:58091/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"your_password"}'
```

The response contains an `access_token` and a `refresh_token`. The Access Token is used for everyday API access, and the Refresh Token is used to refresh an expired Access Token.

### Q: How do I use the Token in API requests?

A: Add an Authorization header to the request:
```bash
curl -X GET http://localhost:58091/api/v1/songs \
  -H "Authorization: Bearer YOUR_ACCESS_TOKEN"
```

Music files, covers, and lyrics are all accessed via song ID endpoints, authenticated with the `access_token` query parameter:
```
http://localhost:58091/api/v1/songs/{song_id}/play?access_token=YOUR_TOKEN
http://localhost:58091/api/v1/songs/{song_id}/cover?access_token=YOUR_TOKEN
http://localhost:58091/api/v1/songs/{song_id}/lyric?access_token=YOUR_TOKEN
```

> The legacy `/music/*` and `/cover/*` Base62-encoded paths have been retired.

### Q: How do I view the API documentation?

A: Start in development mode (`make run`) and visit `http://localhost:58091/swagger/index.html` to view the interactive Swagger documentation. Swagger is not included in production.

## System Requirements

### Q: Is ffprobe required?

A: **No, it's not required.** Songloft uses a pure Go library (`hanxi/tag`) to extract audio metadata and covers, with no external dependencies. Installing `ffprobe` lets you obtain more precise audio technical parameters (duration, bitrate, sample rate). The Docker image already includes ffprobe.

### Q: What do I need for a development environment?

A:
- **Backend development**: Go 1.26+
- **Lynx Web**: Node.js 22 and pnpm 11.15.1 for the default embedded web UI
- **Flutter client**: Flutter 3.41+ / Dart 3.7+
- **Android builds**: You must first accept the SDK licenses with `sdkmanager --licenses`

---

### Q: Local .lrc lyrics not showing / edited .lrc not taking effect?

A:
- Make sure the `.lrc` filename matches the audio file (e.g. `song.mp3` → `song.lrc`). Case variants (`.LRC`/`.Lrc`) and `song.mp3.lrc` forms are all supported.
- A newly placed `.lrc` file takes effect on the **next scan** (no need to check "re-import").
- For immediate effect, tap "Re-fetch lyrics" in the player page (the client clears its local cache and sends a `refresh` request).
- If you've manually adjusted the timeline (`manual` lyrics), sidecar `.lrc` will NOT override your manual version — this is by design.
- Empty (0-byte) `.lrc` files are not recognized as valid lyrics.

---

## Getting Help

- **GitHub Issues**: [https://github.com/songloft-org/songloft/issues](https://github.com/songloft-org/songloft/issues)
- **Project homepage**: [https://github.com/songloft-org/songloft](https://github.com/songloft-org/songloft)
- **Flutter client**: [https://github.com/songloft-org/songloft-player-flutter](https://github.com/songloft-org/songloft-player-flutter)
