# Development Lessons

Evidence-backed lessons for the parent and public host contracts; see the [AI workflow](docs/en/ai-development.md). Subsequent sessions read applicable entries before work. Client, plugin, and device lessons belong in their own repositories.

## Recording and Promotion

- Include rule, scope, failure/fix evidence, successful examples, and independent event dates. Use full repository references and commit SHAs/links.
- `Seen N×` counts distinct dates of independent events, not repeated reviews. Three distinct dates make promotion candidates; mark the authoritative destination. Existing hard rules and serious failures do not wait for three occurrences.
- Never invent counts, resolution status, or validation. Synchronize the [Chinese version](LESSONS.md) and redact sensitive information.

## Entries

### COVER-003 — Validate remote covers before committing the response

- Scope covers songloft-org/songloft#658 at `3c4e67b`. Connection refusal and 404 responses skipped the provider, and HTTP 200 HTML reached clients as artwork.
- Empty chunked bodies and HTML labeled as images passed the original media type check. Inspect the status and the first 512 bytes before forwarding headers. Replace a remote song’s existing URL only after an actual upstream 404 or 410 and successful transfer of the replacement. Check the old URL and manual override again at write time.
- Reading the row back exposed a missed update when sqlc mixed anonymous and named parameters. With all parameters named, two requests trigger one search and concurrent edits survive.
- During the same review, `URL.Query()` dropped a malformed plugin filter and returned IDs from both plugins. All three song list endpoints now use `url.ParseQuery`. `TestSongPluginEntryPathFilter` verifies HTTP 400 for malformed encoding.
- Seen 1× (2026-12-29). Verified locally with `TestSongCoverProviderFallback`.

### Live transcode streams must persist cache and survive client disconnects

- Scope: local/cached `/songs/{id}/play?format=mp3&quality=...` and blocking transcodes. In a worktree based on songloft-org/songloft `7a58a96`, a plain GET hitting `tryLiveTranscodeStream` only piped audio and never wrote cache, so each play re-ran ffmpeg; production `GET /songs/{id}/play?format=mp3&quality=320` repeatedly took 17–30s and never produced `.tc.*.mp3`, while HEAD/prefetch through blocking `GetOrTranscode` did persist. Blocking jobs were also killed by caller ctx/song-switch cancellation (logs `ffmpeg exit: signal: killed` / `context canceled`).
- Fix: full from-start, non-speed-changed, non-partial-Range mp3 live streams Tee raw output into a cache temp file, then atomically rename and update LRU when ffmpeg exits normally. A detachable client writer keeps draining stdout after disconnect, and the playback-activity parent uses `context.WithoutCancel`, so an 18s timeout no longer discards the whole transcode. `GetOrTranscode` jobs run in a goroutine detached from caller ctx (bound to `CacheService.shutdownCtx`). Partial Range/seek/speed streams are not persisted.
- Local verification: macOS arm64, Go 1.27.4 (`-tags dev,lite`), FFmpeg 9.0.2. Real 4-minute 48kHz FLAC and MP3 fixtures requested twice each: after the fix the first live stream took about 2.94s and produced `2.tc.norm-16.320k.mp3`; the second request hit cache in 0.01s with `Cache-Control: public`. Disconnecting at 0.15s still completed and wrote the cache in about 2.9s. Three of four new regressions failed as expected against an overlay of the old implementation (no cache after stream/disconnect, canceled job killed); the partial-Range-no-cache guard passed on both.
- Seen 1× (2026-12-27). Status: local implementation and verification complete, PR pending; production deployment script to be run by the user.

### Keep transcode input open when testing the first live frame

- During [songloft-org/songloft-plugin-miot#173](https://github.com/songloft-org/songloft-plugin-miot/issues/173) integration, songloft-org/songloft `856f258` used `-analyzeduration 0` for explicit MPEG-TS/AAC. FFmpeg chooses its own analysis duration at zero. Two seconds of low-bitrate silence produced no MP3 within five seconds with input open, although the round trip passed when input was closed first. Seen 1× (2026-12-25).
- `eb330dd` sets one microsecond only for that combination. In `TestTranscodeRoundTripWithRealFFmpeg`, read MP3 before closing input, then drain output and check the exit code. `TestPluginTranscodeInputAnalysis` covers unchanged automatic detection and other input combinations.

### Select the system tar.exe explicitly for Windows Bundle ZIP files

- On songloft-org/songloft `1fbf0a4`, the [Flutter build](https://github.com/songloft-org/songloft/actions/runs/50813226253/job/156816482499) reported `spawnSync unzip ENOENT` and the [Lynx build](https://github.com/songloft-org/songloft/actions/runs/50812668602/job/156816718374) reported an unsafe archive. The same valid ZIP reproduced both errors in a simulated environment without unzip. Seen 1× (2026-12-21).
- Use bsdtar from the Windows system directory to list entries, validate paths, then extract with commands such as `tar.exe -tf asset.zip` and `tar.exe -xf asset.zip -C staging`. Git Bash may put GNU tar first on PATH. Report command failures separately from invalid paths.

### Test disconnects and database failures during plugin installation

- For [songloft-org/songloft#646](https://github.com/songloft-org/songloft/issues/646), a slow HTTP download on baseline `e79f6f1` reproduced upstream cancellation when the client disconnected, before package files were written. Real SQLite triggers that rejected writes showed that a failed first install left static files and a failed update left the new ZIP and static files alongside the old database version. Seen 1× (2026-12-20).
- The background-install regression drops the submission response after acceptance, checks that the same request ID resolves the job, and counts one upstream download. The package regressions inject INSERT and UPDATE failures and check the ZIP, static files, database version, and staging directory.

### Verify plugin downloads against a protected attachment route

- For [songloft-org/songloft#642](https://github.com/songloft-org/songloft/issues/642), baseline `441032b` moves the page URL's access token into localStorage. The attachment endpoint of a real disposable server returned 401 with browser credentials alone and 200 with the page's bearer token. File saving uses the WebView's same-origin cookies and adds the page token only to same-origin Songloft API requests. The regression also checks that cross-origin requests and URLs that already contain an access token receive no Authorization header. Seen 1× (2026-12-20).
- With the Lynx `cc0436c8` and Flutter `3a483242` worktrees on an Android 14 emulator, tapping Save in the plugin page wrote all 129 bytes of the protected attachment to Downloads. Cancelling in the system dialog returned `false`. A 404 failed before opening the dialog.
- A separate native Lynx child-frame package repeated the save, cancellation, and 404 checks and matched all 129 bytes in Downloads. The host adds the current session credentials only to the initial same-origin API request. The Android native transport test also verified that a redirected request carries no Authorization header.

### Check how the packaged plugin sends requests when changing call timeouts

- During songloft-org/songloft#635, the host at baseline `dcbf9d5` accepted a timeout header, but the public page helpers omitted it. The release discussed in the issue's added logs used its own `fetch` for the import route, so it inherited the host default. Check which request path the packaged plugin uses before changing the public SDK. [Issue](https://github.com/songloft-org/songloft/issues/635)
- Exercise the public helpers and the Lynx fallback script separately, and test the bounds on explicitly requested timeouts. Clamp in milliseconds before converting to a Go duration so large integers cannot overflow into a shorter budget. Seen 1× (2026-12-14).
- A Chromium run against the real Linux backend imported 320 synthetic tracks. The control request omitted the timeout header and received a 504 after about 30 seconds, with zero playlist members at response time. The test plugin continued writing afterward. The public helper returned 200 after about 32 seconds and saved tracks in input order. Check database state at response time and after background work has had time to run.

### Match SQLite connection settings to the deployment in concurrent pagination tests

- For [songloft-org/songloft#634](https://github.com/songloft-org/songloft/issues/634), authenticated HTTP measurements at backend `5684ce3` used Linux amd64, Go 1.26.0, SQLite 3.53.0, 100,000 songs, and 144,510 playlist memberships. Each of five rounds sent one `offset=2670&limit=30` request alongside five `limit=1` requests, all requesting exact counts. Peak time to first byte was about 2.78 seconds with the single-connection in-memory database and 1.39 seconds with a local WAL database using the production limit of ten connections.
- When investigating concurrent latency in a file-backed deployment, preserve the WAL and pool settings. Record client time to first byte and the server's `dur_ms` from the access log. The original NAS and client network path still need testing. The reported 26.7-second delay did not occur locally. Seen 1× (2026-12-13).

### Limit the database projection for compact batch responses

- At baseline `20a26c5` for [songloft-org/songloft#633](https://github.com/songloft-org/songloft/issues/633), a Linux amd64 fixture with Go 1.26.0 used 500 synthetic songs with 800 KB of plugin metadata per song. The 500 uncompressed single-song HTTP response bodies totaled 400,228,960 bytes. The three playback batch bodies totaled 115,996 bytes.
- Compare both database projections with the same batches, and check the returned IDs and response sizes. Reading complete songs before trimming the response yielded a backend peak RSS of 270,180 KiB. Selecting queue fields and cover and lyrics availability yielded 132,320 KiB. Regression checks verify that full batch values match individual song details and that the compact view preserves playback, cover, and lyrics URLs. Seen 1× (2026-12-13).
- A same-day review measured the default response for 200 songs with large metadata. Making the playback view the default reduced the uncompressed body from 160,098,564 to 51,272 bytes and peak backend RSS from 639,612 to 134,976 KiB. Check compact fields against client cache keys and optional field semantics. The playback view now includes `updated_at` and preserves `bypass_cache: false` for eligible direct links. Plugin-sourced songs omit the flag.

### Verify that cursor pagination can seek within a shared timestamp

- At baseline `fd85f02` for [songloft-org/songloft#632](https://github.com/songloft-org/songloft/issues/632), the SQLite 3.49.1 query plan for `(added_at, id) < (?, ?)` sought on `added_at` alone. Even with an explicit two-column index, it visited earlier rows within the same second.
- Merge the ID range for the cursor timestamp with the range for other timestamps. The project's SQLite 3.53.0 seeks both ranges through the existing index in either direction and uses both `added_at` and `rowid` for the shared timestamp. The regression covers tied timestamps, deletion of the cursor row, and an exactly full last page. Some filter plans return timestamp ties in a different order for offset pagination, so verify the returned IDs before comparing timings.
- The same review used 100,000 songs of a different type at other timestamps. SQLite tried to read both ranges before merging them and scanned the other timestamps even though the shared timestamp could fill the page. Select IDs from the shared timestamp first, use the remaining page capacity to limit the second range, then load the page details. SQLite 3.49.1 ran about 3,600 virtual machine instructions instead of 400,400 and returned the same IDs.
- The final authenticated HTTP run on Linux amd64 skipped the total count for both pagination modes. With 3,244 songs and 14,451 playlist memberships, the median for one 30-song page after position 3,000 was 17.26 ms with offset pagination and 2.23 ms with a cursor. With 100,000 songs sharing a timestamp, the corresponding timings after position 90,000 were 15.47 ms and 1.97 ms. Seen 1× (2026-12-13).

### Measure the page and count queries separately

- For [songloft-org/songloft#631](https://github.com/songloft-org/songloft/issues/631), a fixture with 3,244 songs, 14 custom playlists, and 14,451 playlist memberships reproduced query overhead at baseline `36b9e68`. The SQLite query plan showed that both queries started from the membership table and repeatedly checked the playlist JSON for each excluded label.
- Inspect both queries with `EXPLAIN QUERY PLAN` and measure them separately. The revised query matches playlist labels before looking up members by playlist ID through the existing index. On Linux amd64 with Go 1.26.0 and `hidden,audiobook` excluded, the median of three benchmark runs fell from 13.17 ms to 1.26 ms for the count and from 29.34 ms to 8.40 ms for the endpoint with `limit=30`. For pages that skip the count, verify that both an exactly full final page and an out-of-range page return `has_more=false`.
- The same review reproduced an HTTP 500 with an empty playlist whose labels column held an empty string. Validate the stored JSON and treat invalid values as empty labels, matching playlist reads. The regression verifies default filtering and the exact total. Seen 1× (2026-12-13).

### Test a cache hit when audio at a fixed URL changes

- For [songloft-org/songloft#629](https://github.com/songloft-org/songloft/issues/629), backend baseline `e0a385c` cached both the original 32-second M4A and an MP3 derivative. After the origin switched to a 41-second M4A at the same URL and song ID, playback still served the old file even though the origin had initially sent `no-store`.
- During the same review, Chromium served stale audio from its cache at the old URL. The browser regression first reads that cached copy and then verifies both setting changes return new URLs and fresh audio. The conversion regression also verifies that an initial HEAD only probes the origin and a one-byte Range uses the same representation as the rest of the play. Seen 1× (2026-12-11). [Music caching](docs/en/pitfalls.md#music-cache)

### Review documentation sources and generated output together

- At main repository baseline `a7edcaa`, the documentation build copied labeled GitHub issues and comments directly. The published plugin collection included a third-party platform name that a scan of tracked Markdown alone could not find.
- Update the synced issues and comments on GitHub. Check sources, rendered HTML, exported Markdown, and the LLM index to review material imported from outside the repository. Seen 1× (2026-12-08). [Documentation sources](docs/en/development.md)

### Check tables of contents and API model links in rendered HTML

- At root baseline `4619c80`, the documentation build succeeded, but checking its HTML found two broken link patterns. RepoWiki used GitHub-style heading fragments, and the Swagger generator relied on disabled heading attribute syntax for model links.
- Validate both pages and fragment IDs in the built site, including same-page contents and cross-page model references. Keep existing VitePress IDs, add GitHub-style heading aliases, and emit explicit model anchors. Seen 1× (2026-12-08).
- The same audit found that the default language menu generated nonexistent translation URLs for 24 single-language pages. Check the build's page list and use the target language's homepage when a translation is missing. All 197 built pages passed local link checks, and clicking the language menu in Chrome's desktop and mobile viewports confirmed both translated-page and homepage navigation.

### Use finished audio files for library smoke tests

- After a fresh installation, scan audio that finished copying at least 10 seconds ago. For generated fixtures, backdate their modification time and verify both the scan result and the playback endpoint. Songloft skips recent writes to avoid importing incomplete tracks.
- While verifying the AI installation guide's Compose example at repository baseline `6847287`, the cached development image `sha256:618e702a7d01d420774673ad6ee3feb911640d728311e6d1d844ee990f897847` on Linux skipped a freshly generated WAV. After backdating the fixture by one minute, the same read-only mount imported the file and returned a WAV stream. The library survived container recreation.
- For [songloft-org/songloft#640](https://github.com/songloft-org/songloft/issues/640), `TestPluginWriteAudioTagsAndScan` on the working tree based on `de5fcb0` used the actual QuickJS bridge to edit and move an MP3 larger than 10 MiB. An isolated control that returned the file modification time as `scanReadyAt` imported zero songs. Adding the scanner's stability window and rounding up to JavaScript's millisecond precision imported the destination in one scan. The test observes the real stability window to verify that plugins can use the returned timestamp. Seen 2× (2026-12-08, 2026-12-16).

### Verify plugin manifests through the real scaffolding wizard

- When changing the scaffolder, use the actual wizard to generate the affected templates and run the builder against their manifests. Check the fields written by template overlays and the wizard's generated entry path.
- At `plugin-toolchain` baseline `bded4c3`, the Lynx manifest replaced the selected `persistent-storage` permission with `storage`. The wizard also accepted `1audit_lynx`, which the builder rejected. After the fix, generating Lynx, Vanilla, and Vue projects confirmed that selected permissions reached the manifest and ZIP, the wizard rejected invalid entry paths, and directory names starting with a digit received valid default entry paths. Seen 1× (2026-12-08).

### Verify plugin packaging against the host's permission checks

- Use the host's `AllPermissions` and runtime checks as the source of truth for permission names. The toolchain warns about unknown names and still rejects non-string or empty permission values during manifest validation. Check the host's actual matching behavior before documenting the scope of a wildcard.
- The CLI at `plugin-toolchain` baseline `bded4c3` rejected plugins declaring `events`. With the fix, both build and validation warn and succeed, and the ZIP preserves the original declarations. A matching test against host baseline `f7430af` confirmed that `fs.*` grants `fs`. The music library and external directories require `fs:music` and `fs:external`, respectively. Seen 1× (2026-12-08). [Issue](https://github.com/songloft-org/plugin-toolchain/issues/10)

### Use Android's system DNS in Termux releases

- The logs in [songloft-org/songloft#618](https://github.com/songloft-org/songloft/issues/618) show a refused query to `[::1]:53` for the device vendor’s account service domain. On an Android 14 emulator without `/etc/resolv.conf`, the static Linux build at `a07d8c4` reproduced the same error through a JS plugin's `fetch` call.
- Build for Termux with the Android NDK and CGO enabled. Check that both ARM64 release binaries link to Android's `linker64` and `getaddrinfo`. On the same emulator, the Android x86_64 build reached the device vendor’s account service domain over HTTPS and received HTTP 200. Forcing the Go resolver reproduced the failure. ARM64 Termux device testing is pending. Seen 1× (2026-12-06).
- The first release run at `30bf767` failed on the Ubuntu 26.04 runner because `sdkmanager` was missing from `PATH`. Use `$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager` to install the pinned NDK version. [First release run](https://github.com/songloft-org/songloft/actions/runs/47610397701/job/145959199975)
- The December 13 retest for the same issue logged `version=dev commit=7e19d2f` and `platform=linux-arm64`, and DNS requests to `[::1]:53` were still refused. Both dev Android ARM64 assets from that commit were checked for their SHA-256 digests, Android dynamic linker, and `getaddrinfo`. Give reporters direct links to the Android binaries and use `platform=android-arm64` in the new process's startup log to confirm the build. [Retest report](https://github.com/songloft-org/songloft/issues/618#issuecomment-7661428740)

### Check download endpoints and service-account permissions for self-hosted Windows packaging

- On the self-hosted machine for the Windows Flutter Bundle at `4740c15`, the GitHub Release asset request succeeded. Requests to Google's Flutter storage and `proxy.golang.org` timed out. Check the toolchain endpoints, package registries, and pinned SDK version from the build host before registration.
- The runner's `.env` uses the CFUG mirror listed in Flutter's docs and Goproxy.cn. The Windows machine received HTTP 200 from the CFUG index and the Go module and checksum database paths on Goproxy.cn. All three native MSVC tests for Flutter submodule `bb16282` passed. Seen 1× (2026-12-05). [Flutter mirror documentation](https://docs.flutter.dev/community/china)
- The Node download was slow on the first smoke build. The retry used prewarmed Node and Go caches with the same versions and official checksums as the hosted build. The previous shared FFmpeg artifact was about 75 MB, and the Windows x64 ZIP was about 8 MB. The Windows job downloads its ZIP and the shared resolution manifest. [GitHub-hosted build](https://github.com/songloft-org/songloft/actions/runs/47486767974/job/145573826534)
- During the self-hosted smoke build, concatenating `file://` and the command-line path made the FFmpeg resolver's entry check false on Windows. The process exited successfully without creating the manifest. Convert the entry path with `pathToFileURL` and test the CLI from a path containing spaces. The Windows extraction step uses Git Bash's `unzip`. [Self-hosted smoke build](https://github.com/songloft-org/songloft/actions/runs/47492128795/attempts/2)
- Flutter creates plugin symlinks after resolving Dart dependencies. Check this by creating a symlink with Dart under the runner service account. The check passed after granting `SeCreateSymbolicLinkPrivilege` to `LOCAL SERVICE` and restarting the runner. [Flutter dependency failure log](https://github.com/songloft-org/songloft/actions/runs/47494465138/attempts/1)
- `smtc_windows` builds a Rust library through Cargokit. The self-hosted build initially reported `MSB8066`. Replaying the `smtc_windows_cargokit` target with CMake and `/v:normal` under the runner service account revealed `rustup not found in PATH`. Set up a dedicated MSVC Rust toolchain and use the same account to compile and run a Rust program. [Windows build failure log](https://github.com/songloft-org/songloft/actions/runs/47494465138/attempts/2)
- MSVC on the Chinese-language Windows host read BOM-less UTF-8 source using code page 936 and reported `C4819` for `flutter_window.cpp`. With `CL=/utf-8` on the runner, a C++ compile under the service account confirmed the expected code points for a literal containing Chinese characters and emoji. [Windows compiler failure log](https://github.com/songloft-org/songloft/actions/runs/47494465138/attempts/3) · [MSVC encoding option](https://learn.microsoft.com/en-us/cpp/build/reference/utf-8-set-source-and-executable-character-sets-to-utf-8?view=msvc-170)
- The Windows Flutter Bundle at `a92e5ce` completed the full build and three native tests on `songloft-release-win-x64`. The uploaded ZIP includes the Flutter application, Go backend, WebView test program, FFmpeg, and FFprobe. [Windows self-hosted smoke build](https://github.com/songloft-org/songloft/actions/runs/47494465138/job/145634764066)

### Verify the Windows Bundle dispatcher in the same Release attempt

- The hosted workers at `7a85fa5` and `da3d000` reported `Windows Bundle requires an active main Release`. The Actions job timeline shows that the dispatcher was running at both failure times. The old error omitted the rejected field, so the workflow status returned to either worker is unknown. [First failure](https://github.com/songloft-org/songloft/actions/runs/47611064583/job/145960621085) · [Second failure](https://github.com/songloft-org/songloft/actions/runs/47616145123/job/145976594651)
- GitHub can show a workflow as `queued` while individual jobs are already running. List the jobs for the parent run ID and attempt, then require an active `Dispatch Flutter Windows Bundle` job. Keep validating the workflow path, repository, branch, event, attempt, and backend SHA, and reject completed parent runs. In the controlled CLI replay, the old code rejected a queued Release with an active dispatcher. The updated worker read the build metadata and rejected a dispatcher that had finished. [Actions jobs API](https://docs.github.com/en/rest/actions/workflow-jobs#list-jobs-for-a-workflow-run-attempt)
- Verification covered baseline `da3d000` plus the local changes. The checksum manifest for the script and tests has SHA-256 prefix `bd5c22d85e85`. `node --test scripts/tests/*.test.mjs` passed 98 tests on Linux x86_64 with Node 22.17.1. Hosted and self-hosted packaging remain pending on the fix commit. Seen 1× (2026-12-06).

### Let active GitHub Pages deployments finish

- Issue events cancelled the Pages runs triggered by pushes at `da0cedb` and `f82f1ea`. The final run for `da0cedb` uploaded a roughly 19 MB site artifact, and GitHub Pages returned `deployment_failed` after creating the deployment. The service supplied no more specific failure reason. A later deployment at `f82f1ea` succeeded and both language homepages returned HTTP 200. [Failed run](https://github.com/songloft-org/songloft/actions/runs/47618157454) · [Recovery run](https://github.com/songloft-org/songloft/actions/runs/47622546678)
- Let the active Pages run finish and let GitHub retain the newest pending run. If deployment fails, wait 30 seconds and retry once with the same artifact. A second failure fails the workflow. Verification covered `f82f1ea` plus the local changes. The checksum manifest for the workflow and both guides has SHA-256 prefix `2b8cb4ebbbf8`. `actionlint`, local workflow structure checks, and `npm run docs:build` passed on Linux x86_64 with Node 22.17.1. The local build omitted GitHub Issue data. The updated configuration awaits remote CI verification. Seen 1× (2026-12-06). [GitHub Actions concurrency](https://docs.github.com/en/actions/concepts/workflows-and-actions/concurrency)

### Use static media tools in native fnOS packages

- On the `c1dabf7` working tree, the desktop ARM64 Release versions of FFmpeg and FFprobe required `GLIBC_2.38`, and the x86_64 binaries required additional host libraries. Use pinned OCI layer digests for the static tools on each architecture and inspect the ELF architecture, interpreter, and dependencies with `readelf`.
- Both FPK architectures packaged locally with `fnpack`. The unpacked x86_64 package passed lifecycle, initial scan, song retention after access revocation, WAV-to-MP3 transcoding, and probing checks on Linux. ARM64 execution and fnOS device validation are pending. Seen 1× (2026-12-05). [Packaging script](integrations/fnos/build.py)

### Check the fnOS desktop entry and service settings in the built FPK

- The FPK built from `225c684` contained two desktop entries and no wizard forms. Use one entry for initial setup and daily use, with the same form fields in install, upgrade, and app settings. The manifest, desktop URL, and listener all read `wizard_port`. [fnOS manifest documentation](https://developer.fnnas.com/docs/core-concepts/manifest/)
- The new smoke check rejects the old package's second entry. Both updated FPKs contain three wizard forms and one desktop entry. Linux x86_64 checks covered changing credentials and the port, releasing the old port, and keeping the running process when the requested port was occupied. A playlist created with the old package remained accessible after switching to the new lifecycle scripts and binary with the original database. Wizard rendering, saving, and desktop refresh on a fnOS device remain pending. Seen 1× (2026-12-05). [Smoke check](integrations/fnos/smoke.py)

### Verify Xcode and deployment targets on self-hosted Apple Bundle runners

- The Flutter Apple Bundle at `45ebac1` used Flutter 3.44.6 and Xcode 27.1 on a self-hosted Mac. Running `lipo -verify_arch` on both architectures together failed, while checking each separately passed. The `lipo` from Xcode 26.6 Command Line Tools cleared that check, after which Xcode 27.1 rejected the macOS 10.15 deployment target because it requires 12.0 or later. [Self-hosted build](https://github.com/songloft-org/songloft/actions/runs/47382576311/job/145224824336) · [Upstream Flutter fix](https://github.com/flutter/flutter/pull/188625)
- Use a build environment with Xcode 26.6 to keep the current deployment target. Both Apple Bundles passed on GitHub-hosted `macos-latest` when retried at the same SHA. Seen 1× (2026-12-05). [Hosted retry](https://github.com/songloft-org/songloft/actions/runs/47382576311/job/145242553605)
- In a local workflow test based on `a02764e`, Flutter 3.44.8 fixed the `lipo` check. A step-scoped `XCODE_XCCONFIG_FILE` covered deployment targets in the Xcode project and CocoaPods. Replaying the packaging steps on Xcode 27.1 produced a macOS ZIP whose app declared 12.0 for both architectures and passed signature checks. The iOS IPA declared 15.0 for the app and 16.2 for Live Activity and passed the embedded backend and transcoding symbol checks. The v2.13.15 IPA declared 13.0 for the app. The workflow applies the iOS override on Xcode 27 and later. [Flutter 3.44.8 changelog](https://github.com/flutter/flutter/blob/3.44.8/CHANGELOG.md#3448)

### Retry the first creation request when saving a queue

- Flutter `328ce50` and Lynx `07178b26` left an empty playlist when the creation committed but its response was lost. Retrying the same name returned 409. Save the queue and `request_id` before sending the first request. Bind the creation parameters and playlist ID in one backend transaction so a retry returns the original playlist and cannot attach to a different playlist by name.
- A local proxy dropped the real backend's 201 response. The retry reused the request ID and added tracks to the original playlist. Eight concurrent creation requests returned the same ID. Seen 1× (2026-12-04).

### Distinguish failed radio probes from recognized direct audio

- At `04ef32b`, serving MP3 at a previously detected FLV URL retained the old container and made playback return 502. Keep the old result for an unknown response. Clear the saved container when a probe recognizes direct audio.
- With a local backend and real FLV and MP3 fixtures, an HTML error page preserved the detection. After the source switched to MP3 and the station switched back to Auto, the ordinary playback URL returned HTTP 200 with the complete MP3. Seen 1× (2026-12-04).

### Check which WASM module Lynx actually selects

- In [songloft-org/songloft#616](https://github.com/songloft-org/songloft/issues/616), v2.13.14 preloaded several WASM modules. When diagnosing startup, check the decoder that the runtime selects, the first rendered content, and the startup stage. With the SIMD probe forced to return false in Docker Chrome 121, the release image loaded `legacy-wasm-js.js` and `8585c2144c.module.wasm`. The main page showed the sign-in fields, and the speaker plugin HTML fallback rendered content. The FN App on a physical iOS 16.3 device still needs a retest. Seen 1× (2026-12-04).

### Report a failed backend update check when the version is missing

- Scope is [songloft-org/songloft#613](https://github.com/songloft-org/songloft/issues/613), baseline `b8cb2e43`. An upstream HTTP 200 can carry no version, which may be compared as up to date. Check the response size, JSON type, and version field before comparing versions. Return an explicit error so the client can retry.
- The embedded Web manifest endpoint reads the stable or dev attachment from the fixed Lynx repository. Go regression tests use an HTTP fixture to verify both fixed paths, missing attachments, non-success statuses, invalid JSON, and the size limit. Seen 1× (2026-12-04).

### Rotate refresh tokens in one database transaction

- Scope is [songloft-org/songloft#610](https://github.com/songloft-org/songloft/pull/610), baseline `128ff41`. Conditionally consume the old token and insert the new pair in the same transaction, preserving the session ID from the verified JWT. A real SQLite trigger fails the second insert to check that the first insert rolls back and the old token remains usable. A file-backed test checks that only one concurrent refresh succeeds. Return 5xx for temporary storage errors so clients can keep their credentials. Seen 1× (2026-12-04).
- The same review covered logout with an earlier access token after rotation committed. Logout takes the write transaction before revoking credentials for the session, then invalidates cache entries after commit. With shared legacy IDs it only revokes a uniquely matched refresh token. A regression confirms that another login can still refresh.

### Verify playlist backups through both export and restore

- Apply the same JSON byte limit to imports and exports. Check the completed export in a temporary file before sending a download. Two isolated instances configured for 128 MiB imported, exported, and restored a 68.01 MiB file with matching content digests. Importing the same file with a 64 MiB limit returned 413. Seen 1× (2026-12-04).
- The same review used a SQLite trigger to fail song creation in the second playlist and verified rollback of the earlier playlist and tag. Multipart parsing stops at the closing boundary and retains its request limit.

### Match moved tracks by full relative path and file details

- In [songloft-org/songloft#624](https://github.com/songloft-org/songloft/pull/624), `751d466` could match by filename and approximate duration after an exact path miss. An HTTP export and import regression with two SQLite libraries showed that it added an unrelated track from a different directory to the playlist and copied the source tag onto it.
- Require the full path relative to the destination library, a unique candidate, matching file size, and valid durations for fallback matching. Count unmatched local entries as skipped. On Linux amd64, `TestBackupHTTPMovedLocalSongs` verifies the order and tags of two restored tracks, the unrelated track, and counts on repeat import. Seen 1× (2026-12-07).
- Rechecking the same change with two running servers used different WAV files of equal size and duration. Commit `1c170cf` treated destination `Greatest Hits/01.wav` as source `Artist A/Greatest Hits/01.wav` and copied its tag. Record the full path relative to the known library root on export. For older backups, use the original path or derive the relative path from the explicitly supplied old root. Replaying the case restored only the correct track and left the unrelated track without the source tag.

### Batch ID lookups before bulk writes

- The playlist add endpoint at baseline `6297cdb` batched inserts but passed every ID to SQLite in one validation query. `TestAddLargeQueueToPlaylist` sends 32,767 IDs through the HTTP handler and real in-memory SQLite, covering the parameter limit and duplicates across batches.
- Use the existing batch size for both lookups and inserts. Deduplicate lookup results by ID and preserve request order when appending. The regression checks the final playlist members and their order. Seen 1× (2026-12-04).

### Preserve the request deadline in a custom HTTP dialer

- Scope is [songloft-org/songloft#609](https://github.com/songloft-org/songloft/issues/609) at baseline `8e76236`. Go 1.26.0's `http.Transport` detaches pooled connection dialing from request cancellation, which removes the deadline from the dial context. With deadline forwarding removed, the local HTTP regression test reproduced a zero deadline at the dialer.
- Store the deadline as a context value on the restricted request and restore it in the custom `DialContext`. DNS and successive address attempts then share the remaining time. `TestPluginNetworkRestrictionKeepsDialDeadline` exercises the HTTP transport and checks the deadline received by the dialer. Seen 1× (2026-12-04).

### Check existing plugin behavior when hardening the runtime

- Scope is [songloft-org/songloft#611](https://github.com/songloft-org/songloft/pull/611) at baseline `dbe9b219`. The existing Go suite passed at candidate commit `be668458`. Additional checks found a plugin route returning 302 without `Location`, a dual-stack hostname failing to reach its IPv4 listener, and a busy VM keeping its environment ID after a destroy timeout.
- Exercise a regular redirect through the plugin HTTP router, retain TCP fallback across validated addresses, and signal the target VM during destruction while releasing the registry lock before waiting. The repository's plugins supply no resume position to `serveFile`, so the existing end-of-track guard stays in place.
- The same review added cases for explicit default WebSocket ports and cache eviction with a relative directory and an absolute `cache_path`. Normalize default ports before comparing origins and use absolute cache index keys. Seen 1× (2026-12-04).

### Verify submodule commits can be checked out from their remotes before pushing the parent

- Parent commit `6655258` referenced Lynx commit `b4b2bac3`, which existed only locally. Both [Release](https://github.com/songloft-org/songloft/actions/runs/46838205746/attempts/1) and [Pages](https://github.com/songloft-org/songloft/actions/runs/46838205659/attempts/1) reported `upload-pack: not our ref` when checking out the submodule.
- Push the submodule commit to its remote before pushing the parent. Set `git config --local push.recurseSubmodules check` in the parent so a plain `git push` checks the submodule references being pushed. Temporary Git repositories confirmed that the check blocks an unpublished reference and allows the push once the child commit is published. To verify the remote used by CI, fetch the exact SHA from an empty Git repository.
- After pushing `b4b2bac3`, [both Lynx checkout jobs in Release](https://github.com/songloft-org/songloft/actions/runs/46838205746/attempts/2) passed and [Pages](https://github.com/songloft-org/songloft/actions/runs/46838205659/attempts/2) deployed successfully. Seen 1× (2026-12-02).

### Reuse the Gradle dependency cache for Android APK builds

- Maven Central returned HTTP 429 for multiple Gradle classpath dependencies in the [parent Android Bundle job](https://github.com/songloft-org/songloft/actions/runs/46838205746/job/143345378899) at `6655258`. The [standalone client job](https://github.com/songloft-org/songloft-player-lynx/actions/runs/46847852029/job/143346297743) at the same Lynx commit, `b4b2bac3`, restored the default-branch Gradle dependency cache and completed the APK build and native unit tests.
- Use `gradle/actions/setup-gradle` in the parent Android matrix to reduce repeated dependency downloads. The [first build](https://github.com/songloft-org/songloft/actions/runs/46849806339/job/143366679739) at `138c886` started with an empty cache, uploaded the APK, and saved the Gradle dependencies. The [full Release](https://github.com/songloft-org/songloft/actions/runs/46849806339/attempts/2) passed after rerunning the iOS job cancelled by runner capacity, and the published `version.json` identified `138c886`.
- The [Flutter Android Bundle job](https://github.com/songloft-org/songloft/actions/runs/47016702684/job/143951952899) at `b2ed5d7` loaded Java 17 successfully, but both attempts to resolve the Gradle classpath failed with HTTP 429 from Maven Central. The Flutter job also uses `gradle/actions/setup-gradle`, restoring dependencies after clearing the Go build cache and before building the APK. Saving and restoring the Flutter Bundle cache still needs verification in CI.
- The [standalone Flutter APK job](https://github.com/songloft-org/songloft-player-flutter/actions/runs/50694087242/job/156427826028) at `4a2f696` received HTTP 429 from Maven Central while resolving Kotlin dependencies. The job lacked a Gradle dependency cache and now runs `setup-gradle@v4` after Java setup. Workflow structure checks passed, and the hosted APK build, cache save, and restore are pending verification. Seen 3× (2026-12-02, 2026-12-03, 2026-12-21). Consider adding Gradle dependency caching to the shared release conventions for standalone and Bundle APKs.

### Verify the saved proxy default and an explicit direct connection

- Scope is the plugin store refresh API at parent baseline `9471356`. With a saved GitHub proxy, the previous API still connected directly when the request omitted `github_proxy`. The single-source and all-sources regression cases both failed. [songloft-org/songloft-plugin-registry#21](https://github.com/songloft-org/songloft-plugin-registry/pull/21#issuecomment-7336993532)
- Read the saved value when the request omits the field, connect directly to GitHub for an explicit empty string and use the request override for a non-empty string. Use temporary SQLite and a local HTTP fixture to assert the actual destination, including direct requests with a private source token and anonymous requests to the mirror. Seen 1× (2026-12-02).

### Verify both the rendered layout and the decoded documentation image

- Scope: Lynx Web documentation screenshots, parent baseline `32105a6`, Lynx `b4c42b02`.
- Evidence: Browserless page initialization temporarily changed the phone viewport to 800px. The first home image measured 780 × 1688 and showed the desktop sidebar. FFmpeg’s WebP muxer also wrote a zero RIFF size for some frames on non-seekable stdout. FFprobe read their dimensions, but Pillow failed to decode them.
- Done right: connect directly to headless Chrome over CDP and wait for the Lynx `data-breakpoint` to match the viewport. Send the encoded frame directly with FFmpeg’s `image2pipe` and decode each output to check its dimensions and content.
- Seen 1× (2026-12-01).

### Check downloads when Flutter Windows dependency verification fails

- Scope is the parent repository's Flutter Windows Bundle at backend commit `a313ac9`, Flutter submodule `169eb67`, and Flutter SDK 3.44.6.
- Go compilation and all three WebView tests passed in the [failed job](https://github.com/songloft-org/songloft/actions/runs/46591178105/job/142450637710). During CMake configuration, `media_kit_libs_windows_video` 1.0.11 downloaded `ANGLE.7z` and reported an MD5 mismatch. Upstream CMake does not read the download status. Running the same verification function locally on an incomplete download reproduced the error. With the complete v1.0.1 asset from the GitHub Releases API, the same function replaced the damaged copy and verified the download.
- Check the pinned URL, download status, and file digest, then compare builds using the same workflow, Flutter submodule, and SDK. The [earlier job](https://github.com/songloft-org/songloft/actions/runs/46567047355/job/142370050981) and the [job at `32105a6`](https://github.com/songloft-org/songloft/actions/runs/46591882757/job/142457462692) both uploaded Windows ZIPs. Keep the digest check enabled. The download status of the failed job is unknown.
- Seen 1× (2026-12-01).

### Check the running executable when diagnosing Docker version mismatches

- Scope: [songloft-org/songloft#603](https://github.com/songloft-org/songloft/issues/603), release image `v2.13.13` (`57a9f6b`), fix worktree based on `1b802a5`.
- Evidence: Docker runs `/app/data/songloft`. The old entrypoint parsed the major version of `v2.13.13` as 0 and retained the unprefixed `2.8.2`. Linux amd64 Docker reproduced the issue using the release image and an old backend rebuilt with the reported version metadata. The fixed entrypoint made the HTTP version, Git commit and build time match the running executable's CLI output.
- Rule: Check the image executable, the data-volume executable and the HTTP response during diagnosis. Strip the optional `v` before comparing stable version components. Cover replacing an older binary and retaining equal or newer versions in regression tests.
- Seen 1× (2026-11-30).

### Document the path base for organization requests and preview responses

- Scope: The file organization API and its plugin callers. After restoring `v2.13.13`, the reporter confirmed that preview and execution succeeded with a relative path and reported converting preview paths before execution in the plugin. [songloft-org/songloft#602](https://github.com/songloft-org/songloft/issues/602#issuecomment-7300540337)
- Rule: The preview response's `new_path` already includes the library root. For execution, reuse the `target_path` from the preview request, such as `Artist/Album/Track.flac`. [Songs API](docs/en/repowiki/API%20接口参考/歌曲%20API.md#5-file-organization)
- Seen 1× (2026-12-01).

### Audit every entry point that writes tags to the same file

- Scope: [songloft-org/songloft#596](https://github.com/songloft-org/songloft/issues/596), parent baseline `3b800e4`, tag library baseline `146a98e`.
- Evidence: Title, lyrics and artwork used full rebuilds for formats omitted from the incremental path. Custom label sync bypassed incremental writers even for MP3, FLAC and M4A. The song details action separately used an empty object for explicit sync.
- Rule and verification: Send the intended fields at each entry point and let the container writer determine whether a safe write is available. The HTTP regression gives the database different artist and year values from the file, verifies title, lyric and custom label updates, and covers explicit sync and protection for shared CUE audio.
- Seen 1× (2026-11-25).

### Check host interfaces for plugin compatibility on development builds

- The Music Scraper previously probed a single write method and showed a fixed minimum version when it was missing. Two servers can both report `dev` while exposing different interfaces based on their build sources.
- Plugin commit `16807dd` checks the required methods and reports what is missing. The same [CI artifact](https://github.com/songloft-org/songloft-plugin-music-scraper/actions/runs/45127785371) was tested on servers built from `9812394` and a worktree based on it with the scraper interfaces. Both reported `dev`. The first listed six missing methods, and the second loaded the directory list.
- Seen 1× (2026-11-23).

### Verify JSON request bodies through the installed plugin route

- Scope is the Lynx Music Scraper plugin's `onHTTPRequest`, on a server worktree based on `9812394`.
- Docker Chrome loaded the directory list in the Web fallback. Clicking Start Scraping returned an invalid request body. The host bridge supplied a UTF-8 string while the SDK type declared `Uint8Array | null`. Passing the string to `TextDecoder` failed.
- Parse `String(req.body ?? '')` according to the runtime contract. After reinstalling the ZIP, directory and preset controls worked at 320, 600, 960 and 1440 logical pixels in Chrome. The plugin POST started the job, reload reconnected to it, and confirmation left two tracks marked as written.
- Seen 1× (2026-11-23).

### SCAN-FORMAT-001: Test the default playback URL when adding a scan format

- The backend baseline for local DTS support was `01284955a6e1272b2dfb0fb03b2dcadca5f2c831`. [songloft-org/songloft#588](https://github.com/songloft-org/songloft/issues/588)
- Disabling the migration in isolation led the scanner to discover zero songs from valid DTS fixtures. Restoring only the previous playback behavior made an imported song's default URL return raw DTS. The existing Docker image's ffprobe could not read the same fixture.
- Add the extension in both the migration and the scan fallback lists, reuse ffprobe for technical metadata, and use the existing compatibility transcode for default playback. Test a scan migration with `UpTo` so later migrations do not alter its expected result. Enable the corresponding demuxer in the slim Docker and Bundle tools.
- Both `.dts` and `.DTS` files imported. A 5.1 source produced stereo MP3 by default and retained six channels with explicit FLAC. Range and HEAD passed. The backend scanned and streamed DTS and DTS-HD using locally built Linux FFmpeg 8.0.1 tools. Clicking the library entry in Docker Chrome initiated an MP3 response at the default URL and advanced playback.
- Seen 1× (2026-11-21).

### CI: Start a new release run after changing signing configuration

- [Backend Release](https://github.com/songloft-org/songloft/actions/runs/44754365874) built Bundle test packages and skipped `Create Release` while Lynx desktop and Android signing were missing. After the secrets were added, the docs-only push triggered the documentation site.
- Run the workflow manually in the repository where signing changed. Verify the publishing job and the target Release assets. See the [Bundle release guide](docs/en/bundle-mode.md#release-triggers-and-signing) for identities and triggers.
- The [first signed build](https://github.com/songloft-org/songloft/actions/runs/44830577454) hit a Maven Central `429` during Android Gradle dependency resolution. The [next backend run](https://github.com/songloft-org/songloft/actions/runs/44832013772) passed with the same signing configuration and published the Bundle installers and signed manifests.
- Seen 1× (2026-11-21).

### BUNDLE-FFMPEG-001: Multi-platform assets must bind to one Release identity

- Scope: Flutter/Lynx Bundle builds in the backend Release and assets from `tools/ffmpeg-builder`.
- Rule: resolve one concrete Release tag for `dev` or stable at build start, validate the manifest source commit, platform, ABI, size, and SHA-256, then give `ffmpeg-resolution.json` to every matrix job. Platform jobs must not download a rolling `latest` file directly.
- Correct example: the resolution records `release_tag`, `source_commit`, `manifest_sha256`, and each asset digest. Retries reuse the recorded URL and digest.
- Seen 1× (2026-11-20). [FFmpeg dev CI](https://github.com/hanxi/ffmpeg-builder/actions/runs/44751699585) published assets for ten targets. [Backend CI](https://github.com/songloft-org/songloft/actions/runs/44754365874) verified the same manifest and produced Lynx installers for Android, iOS, Windows, and both macOS architectures. Device installation and playback remain to be verified.

### BUNDLE-FFMPEG-002: Preserve empty input options in the native FFmpeg runner

- Scope: the iOS Bundle FFmpeg runner and its loopback radio and HLS gateway.
- Evidence: on the backend worktree based on `c6eb437`, the Linux native `TestHLSTranscodeRealFFmpeg` failed when the runner parsed FFmpeg options from a string. The HLS gateway supplied an empty `http_proxy`. Setting the `AVDictionary` directly restored real TS, HLS, AES-128 HLS, and cancellation coverage.
- Correct example: use `av_dict_set` to pass values verbatim, including an empty proxy and HTTP headers with trailing CRLF, and retain the input protocol and format allowlists.
- Seen 1× (2026-11-20). Status: verified through the Linux native runner. iOS device acceptance is pending.

### BUNDLE-FFMPEG-003: Compile the native bridge against the release FFmpeg headers

- Scope: the iOS Bundle native bridge and the backend's Linux quality checks.
- Evidence: `b786eca` compiled locally with FFmpeg 5.1. The newer headers in Release CI run `44745510791` had removed `FF_PROFILE_AAC_LOW`.
- Rule: use `AV_PROFILE_AAC_LOW` with a conditional compatibility definition for older headers. Keep the native CI tests to catch FFmpeg version differences between local and release environments.
- Seen 1× (2026-11-20).

### BUNDLE-PORT-001: Synchronize dynamic ports to every URL generator after listening

- Scope: Bundle mobile backends, JS plugin host addresses and internal plugin proxy URLs; [songloft-org/songloft-player-lynx#16](https://github.com/songloft-org/songloft-player-lynx/issues/16), parent baseline `dff636c`, Lynx baseline `c403ea0`.
- Failure evidence: the report logs show the backend initialized with requested port `0`, the actual listener used `33807`, and the speaker plugin's host bridge still generated `localhost:0`. Ordinary local playback in the same log used the actual `127.0.0.1/play`, isolating the defect to URL generators that captured the port before startup.
- Rule and fix: after `net.Listen` returns, propagate the actual port to `InternalURLResolver`, the JS plugin manager, and existing bridge handlers before accepting requests. Returning the dynamic port to the client or writing it to configuration is insufficient when another address generator cached the startup value.
- Validation: added regressions for resolver port updates, manager updates to existing bridge handlers, the host URL, and the mobile listener entry. `make check` and `go test ./internal/app ./internal/services ./internal/jsplugin ./mobile` pass. Lynx Android device and speaker retest remain for the reporter's environment.
- Seen 1× (2026-11-20). Status: local uncommitted parent-repository fix.

### JSPLUG-003: Include the deployment path in plugin host base URLs

- Scope: JS plugin host bridge, [songloft-org/songloft-plugin-miot#149](https://github.com/songloft-org/songloft-plugin-miot/issues/149), backend fix baseline `4e90470`.
- Evidence: On Linux amd64, Songloft v2.13.12 (`8c014b3`) and 智能音箱插件 v2026.11.20.1 deployed under `/songloft` returned 404 for the unprefixed `/api/v1/songs/stats` when opening and refreshing the speaker page in a browser.
- Correct example: Pass the router's `BasePath` to the bridge handler. Build URLs for `getHostUrl()` and `getNetworkAddresses()` with the same function so plugins can append `/api/v1/…` directly. Cover root, single-level and nested deployment paths as well as dynamically assigned ports.
- Verification: Both subpath regressions failed before the fix. Afterward, `make check`, targeted race checks and real plugin HTTP requests for all three deployment paths passed. Docker Chrome displayed the playlist control on load and reload, and the plugin response included the all-songs playlist. Playback on a physical speaker remains unverified.
- Seen 1× (2026-11-20). Status: local uncommitted backend fix.

### PLAY-STREAM-001: Register speaker playback streams and reclaim them on session switches

- Scope: local-song playback, playback-activity sessions, and authentication context; [songloft-org/songloft#584](https://github.com/songloft-org/songloft/issues/584), baseline `7dede0c`.
- Failure evidence: the report log contains multiple `/songs/{id}/play` requests for the same song. Some stay open for tens of seconds to 19 minutes while the bytes sent remain far below the declared length. The old local `http.ServeFile` path did not register playback activity, and the typed `client_id` key written by authentication differed from the string key read by playback activity, so production requests could not cancel old streams by client session.
- Rule and fix: authentication middleware and playback activity share one typed context key. Register formal playback as `CatPlay` and reclaim old playback streams when the same session switches songs. Serve local and cached files through a context-aware `ServeContent` wrapper that preserves Range and conditional-request semantics and stops the stream before its next read or write. Keep same-song requests for synchronized playback to multiple speakers, and leave prefetch and transcode entries unaffected.
- Validation: the isolated baseline failed both the new authentication and local-stream-reclamation regressions, while the fix passed. `make check`, targeted playback/authentication/playback-activity tests, and `CGO_ENABLED=1 go test -race ./internal/services/playactivity ./internal/middleware ./internal/handlers -run 'TestGetSongPlay'` passed. Real speaker output, external mechanical-disk throughput, and Docker deployment remain unverified.
- Boundary: the complete `go test -race` run reported existing goose global `SetBaseFS` / `SetDialect` races in the parallel subtests of `TestPlaylistCoverRemoteTimeoutStillServesLocalMember`. The log is `/tmp/songloft-584-race-full.log`; the race has no call relationship with this playback change.
- Seen 1× (2026-11-19). Status: local uncommitted implementation; the reporter's device environment still needs retesting.

### BUNDLE-ANDROID-001: Verify embedded SQLite inside the app sandbox

- Scope: Flutter and Lynx Android x86_64 Bundle builds. Backend commits `8c014b342ea69683293fec729e9396a925b94e66` and `81204e279428db3565f4c33df176a76f7fbf4514` use the same modernc SQLite and libc versions.
- Evidence: Go libraries taken from the published Flutter 2.13.12 APK and the Lynx candidate APK both terminated on the legacy Linux `lstat` call in the same test app on an Android 14 x86_64 emulator. The library with the Android NDK SQLite driver returned health check HTTP 200 in that host. See `/tmp/songloft-bundle-build.v9dPHY/sqlite-android-harness/{results,crashes}.log`.
- Rule: Limit the fix to the verified Android x86_64 gomobile path and reuse the existing SQLite files, migrations and sort functions. Record driver selection on the other architectures. Check APK builds and backend startup separately, and verify the complete UI on a device.
- Seen 1× (2026-11-18).

### RADIO-001: A radio entry point's URL suffix can differ from its media format

- Scope: [songloft-org/songloft#578](https://github.com/songloft-org/songloft/issues/578), radio playback URLs and server-side audio extraction, baseline `81204e279428db3565f4c33df176a76f7fbf4514`.
- Evidence: The numeric live-stream URL redirects twice to an HLS master playlist whose segments carry HEVC and AAC. The baseline add-radio response emitted `/play`, which selects progressive playback in the client. With HLS mode, it emits `/play.m3u8` and the proxied segments decode to HEVC frames. Switching the same station to audio-only yields a single MP3 track. See `/tmp/songloft-578.jCp7cj/{baseline,live}.log`.
- Rule and example: Persist the playback mode the user selects and keep the original entry URL so its redirects continue to work. Emit a client playback path that reflects the final response format. Use the [live stream gateway](docs/en/pitfalls.md#hls-proxy) for audio extraction and destination validation.
- Seen 1× (2026-11-18).

### RADIO-002: Start live repackaging based on client playback capability

- Scope: [songloft-org/songloft#579](https://github.com/songloft-org/songloft/issues/579), backend baseline `3184a8b745a4e834c4607ba34bc13caa45601aee` and Lynx baseline `debad6e80f422c9ed092fa3a5e4af21d34426a83`.
- Evidence: The old FFmpeg allowlist rejected a local FLV before producing any bytes. Allowing FLV produced single-track MP3. The real Huya source worked through the backend with the existing radio user agent, yielding original FLV, H.264 and AAC HLS segments, and single-track MP3. See `/tmp/songloft-579-verify.IUctyN/actual-source.log`.
- Rule and example: Persist the source container and publish a playback URL that identifies it. Create HLS sessions only for active clients that need compatible output and release them on cancellation. Retry ordinary interruptions on the original path. Use one browser media element for direct playback and fullscreen, and verify playback time, decoded frames, and the number of upstream requests.
- Playback path follow-up on baseline `00162dd`: GET and HEAD for `/play.m3u8` returned 200 for an HTTP-FLV station, and a mismatched suffix canceled active playback. Both suffixes now validate the station mode before contacting the source or activating playback. The regression checks the 404, upstream request count, and existing playback context. [#579 follow-up](https://github.com/songloft-org/songloft/issues/579#issuecomment-7082650501)
- Probe auto mode before publishing a playback path. Extensionless FLV and HLS behind a `.php` redirect fixtures verify correct suffixes after creation, a source change, and an explicit switch to auto. Store the user-selected mode and probe result separately, and reject stale writes for a replaced source.
- Bulk Auto follow-up (2026-12-04, `9438eb04`): each of ten sources with a roughly 1.65-second delay was recognized individually. The old three-second batch budget recognized four. Start each deadline when a concurrency slot becomes available, and size the client timeout for the batch. The SQLite trigger must also preserve previous results for the same URL. The candidate backend recognized all ten controlled sources and four public sources from the issue over HTTP.
- Follow-up review: When three eight-station batches competed for probe slots, all three timed out after recognizing four stations each, even though all modes had already been saved. Probe first, check the station snapshot, and commit modes and detections together. Admit one batch that requires probing at a time. The retest completed one batch and returned 503 promptly for the other two with their original data intact. Focused tests also cover cancellation and manual edits during probing.
- Seen 1× (2026-11-19).

### RADIO-003: Reopen the station entry when a live FLV feed ends

- Scope is the [songloft-org/songloft#579 follow-up logs](https://github.com/songloft-org/songloft/issues/579#issuecomment-7056482402), backend baseline `47458a95dae6f8e5560814c6c71dc4267bea62f8`.
- Evidence: the attachment recorded a playback request of about 123 seconds. The two reported Huya stations ended at roughly 128 and 131 seconds on the local baseline. A controlled FLV fixture showed that the old handler ended the response after opening the redirect entry once.
- Approach: after a clean EOF, reopen the saved station entry for a fresh redirect within the same MP3 response. Send a bounded amount of silence at the frame rate while waiting for audio. The fixture checks the second entry request, decodability across the MP3 join, EOF for fixed-length media, and playback from the explicit MP3 path with only a query token.
- Verification: both Huya stations ran for 155 seconds on each of `/play` and `/play.mp3`, with a maximum gap of about 0.30 seconds between reads in the same response. Docker Chrome played a fixture that ends after six seconds through two upstream requests, reaching 9.19 seconds with one playback response and no `waiting` events after startup.
- Reconnection follow-up: the reporter measured 2.88 and 2.02 seconds of inserted silence within one 362-second response. With backend baseline `bcbd41c`, traces of the two Huya stations found that FFmpeg still emitted buffered audio for about five to six seconds after upstream EOF. The gateway now opens the station entry at EOF and hands that connection to the next encoder. Over 155 seconds per station, the observed silence dropped from 2.016 and 1.728 seconds to 0.576 and 0.288 seconds. Regression tests cover single use of the prepared response, an ordinary retry after a failed early fetch, and cancellation of an unused connection. The improvement remains to be tested on the L17A. [Reporter’s long playback test](https://github.com/songloft-org/songloft/issues/579#issuecomment-7062955987)
- Later reproduction attempt on baseline `00162dd`: on Linux amd64, the real `StreamAudio` path and FFmpeg served two public Huya stations for 385 seconds each, with three upstream reopenings per station. The longest silence sequences were 48 and 36 frames (1.152 and 0.864 seconds). The 4.03-second case did not recur. Measure inserted audio and HTTP read intervals independently. This test received streams with an HTTP client and sent no audio to a speaker. [Device and server retest report](https://github.com/songloft-org/songloft/issues/579#issuecomment-7082650501)
- Seen 1× (2026-11-21).

### LYNX-CACHE-001: Reference versioned host scripts directly from the fallback page

- Scope: Lynx plugin fallback pages in Electron and system WebViews, [songloft-org/songloft-plugin-miot#143](https://github.com/songloft-org/songloft-plugin-miot/issues/143), server baseline `b6719811adbf56737ec08f45ec2bcfb636aa209a`.
- Evidence: the [desktop fix](https://github.com/songloft-org/songloft-desktop/commit/502688952fe0198d9e78dc7acc2c6716f9dde9d2) records that the old unversioned shim was cached for a year and did not set the Lynx bundle URL. The regression test fails with the old Go routes overlaid because the page still uses fixed URLs.
- Rule and correct example: rewrite the generated shim reference when serving fallback HTML. Version the shim and bridge module by embedded content. Plugins generate their bundle URLs and the host reads the declaration. A browser with an immutable cached response can keep using it without requesting the URL, so changing its response headers alone is insufficient.
- Verification: Docker Chrome reused an immutable legacy shim fixture, then opened the released smart speaker plugin package under a deployment subpath. All three new assets and the plugin API returned 200. Evidence is in `/tmp/songloft-lynx-cache-1yoKQ2/`. The Electron app and native Lynx frames were not exercised.
- Seen 1× (2026-11-18).

### SCAN-EXCLUDE-001: Explain scan exclusions separately from playlist exclusions

- Scope: targeted scanning, exclusion diagnostics and client scan controls; songloft-org/songloft#573, baseline `4e73b078d86472e0c3409d24a87a6aca2b82380a`.
- Evidence: the reporter excluded `yt-dlp` from scanning to avoid many one-song folder playlists. Targeted descendants inherited that rule; the old endpoint accepted a job which discovered no songs. Removing the start guard in isolation makes the new regression observe 200 and background work; removing traversal diagnostics loses actual pruned directories.
- Rule / Done right: share scanner matching to return paths and matching rules. Refuse all-excluded roots; scan mixed roots normally and explain skipped directories. Count pruned directories without walking them to estimate song counts. Preserve exclusions and cleanup without a temporary bypass; use existing `auto_create_exclude_dirs` for automatic-playlist-only exclusions. Real HTTP, positive/negative client tests and verification limits are in the [record](docs/en/issue-573-scan-exclusions.md).
- Seen 1× (2026-11-17). Status: local implementation and verification complete; the user subsequently authorized commits, pushes and an Issue reply, with delivery tracked in this batch's record. Local fixtures do not establish acceptance on the reporter's Docker instance.

### HTTP-PROXY-001: Independent plugin transports must explicitly use the global proxy

- Scope: QuickJS `fetch`, `songloft.net.httpStream`, and the shared proxy contract; [songloft-org/songloft#575](https://github.com/songloft-org/songloft/issues/575), baseline `8177b2f208d8436f24a97e08a4ae237f372f88c5`.
- Evidence: the setting endpoint saved the proxy, but the runtime's normal and insecure TLS transports had no `Proxy` function. Four request regression groups failed on the original implementation with zero proxy hits, while the loopback bypass control passed. Checking saved configuration or the plugin store client alone cannot establish that plugin `fetch` uses it.
- Rule and Done right: both separate TLS pools call `httputil.ProxyFromGlobal` per request, retaining redirects, permissions, and loopback semantics. Switching / clearing the proxy in an existing JS environment and race checks passed. The released lyrics plugin obtained fixture lyrics for exact / fuzzy search through real CONNECT tunnels, while a local custom source still connected directly. See the [verification record](docs/en/issue-575-verification.md).
- Seen 1× (2026-11-17). Local fix and verification complete; commit, push, and dev build status are tracked in the delivery evidence. The reporter's Docker, mihomo, and live LRCLIB network remain unverified.

### HTTP-PROXY-002: Verify proxy environment fallback in a fresh process

- Scope: plugin backend HTTP requests, [follow-up on songloft-org/songloft#575](https://github.com/songloft-org/songloft/issues/575#issuecomment-7095407548), baseline `0ed7f396be4851081ffd35f6b3e7b8bdcee01ee4`.
- Evidence: the reporter confirmed that the web setting worked. The original implementation recorded zero hits on the HTTP and HTTPS environment proxies in a fresh-process regression. With fallback enabled, the released lyrics plugin in Docker host networking completed exact and fuzzy searches through the environment's CONNECT proxy. Saving a proxy switched requests immediately. Clearing it restored the fallback.
- Rule: Go caches the process environment on the first call to `http.ProxyFromEnvironment`. Use a fresh process to set the variables and verify protocol selection, `NO_PROXY`, and application setting precedence so the test is independent of the host proxy and test order.
- Seen 1× (2026-11-23).

### SCAN-ORDER-001: No-op automatic playlist updates still change ordering through triggers

- Scope: rebuilding automatic playlists and default listing order; [songloft-org/songloft#573](https://github.com/songloft-org/songloft/issues/573), baseline `8177b2f208d8436f24a97e08a4ae237f372f88c5`.
- Evidence: with real in-memory SQLite and baseline generated queries restored, two regressions exposed timestamp changes reordering legacy playlists with equal positions, and new automatic playlists preceding manual playlists because position defaulted to 0. Removing only the explicit timestamp assignment still fires the database timestamp trigger and does not prevent redundant updates.
- Rule and Done right: issue no UPDATE when metadata is unchanged. Append automatic playlists transactionally, matching regular creation. Cover both legacy equal-position data and new directories, while verifying membership/actual cover changes and retained custom positions/pins.
- Validation: both final ordering regressions failed as expected under the baseline-query overlay. The fix passed full `make check`, automatic playlist tests, and a real file-move/scoped-scan/manual-add HTTP scenario; see the [verification record](docs/en/issue-573-verification.md). The original missing-song report remains unreproduced; the ordering fix does not establish full issue resolution.
- Seen 1× (2026-11-17). Ordering partial fix verified locally; commits, CI, and version availability follow the subsequent #573 replies.

### LICENSE-001: Audit license texts, package metadata, and distributed copies across repositories

- Scope: themes, plugins, toolchain, and client declarations; parent baseline `44309463af527e5aff5273ef7abc74d820b8a6d3`.
- Evidence: the local 21-repository audit on 2026-11-17 found eight subrepositories without a root LICENSE. Subsonic's README said MIT although `plugin.json` declared Apache-2.0 from its first commit. Seven toolchain packages declared MIT from creation, so their difference from the root README alone did not establish a stale declaration.
- Rule and Done right: trace loaded assets and packaged files, comparing declarations with full texts. Add the standard Apache-2.0 text to repositories already declaring it; give each npm package the LICENSE matching its own metadata and verify inclusion with `npm pack --dry-run --json --ignore-scripts`. Document the seven MIT exceptions in the toolchain README, preserve third-party licenses, and include LICENSE in the base scaffold template.
- Validation: all eight root LICENSE files match the parent's text byte for byte; all 12 toolchain npm packages include matching texts. Local evidence, worktree identities, and relevant Not run items: `/tmp/songloft-license-fix-20261117/verification.json`. Commit SHAs, pushes, and automatic workflow results are recorded separately in `delivery.json` in the same directory.
- Seen 1× (2026-11-17). Local corrections complete; commits, pushes, and automatic workflow checks follow this batch's authorization.

### LYNX-FALLBACK-001: Connect WebView fallback routes to the distributed runtime

- Scope: the shared HTML fallback used when Flutter opens Lynx plugins. Parent baseline `39cc87db2a1b92f0be2d96741dc3a1178a1ea7c3`; Flutter baseline `7fc5a04e4c65dfe54b0df299671bbecd2b4f8478`.
- Evidence: the existing Docker instance returned 404 for `/api/v1/jsplugin-assets/web-core/static/js/client.js`, while embedded `/web-core/static/js/client.js` returned 200. The old route only searched standalone disk directories. An isolated fallback page on Android 14/API 34 x86_64 with system WebView 113.0.5672.136 reproduced the blank screen and undefined `lynx-view`. Reusing embedded assets made the released smart speaker plugin 2026.11.16.2 package display device, playlist, and settings controls and issue business API requests.
- Rule and Done right: inject the embedded web-core FS into the plugin manager during application assembly, then serve JS/CSS/WASM through plugin asset routes. Preserve complete disk overrides without mixing runtime versions. Fixed filenames use `no-cache`, rather than a year of immutable caching across upgrades. A development environment with a manually copied web-core does not prove the released image works.
- Validation: `make check`, Swagger generation, and resource/path/MIME regressions passed. An isolated disk-only implementation made all four resource cases fail with 404 and restored the blank Android page. Evidence: `/tmp/songloft-flutter-lynx-20261117/`, including `check.log`, `assets-before.log`, `webview-{before,inspect-final}.log`, `before-webview.png`, and `android-webview.png`. Final worktree identity: `worktree-final.json`.
- Boundaries: system WebView screenshots use a minimal Android host; an actual ADB tap opened settings (`android-settings.png`). The full Flutter debug build was deliberately stopped during Gradle dependency resolution without producing an APK (`flutter-debug-build.log`). Full Flutter package interaction, physical phones, speaker audio, and iOS/macOS/Windows are Not run. Lite and older builds embedding Flutter still require a standalone web-core directory. The user's Docker was not replaced. Commit, push, and CI for the same SHA are checked separately; stable releases and deployment require separate acceptance.
- Seen 1× (2026-11-17). Server fix and system WebView comparison verified.

### CI-004: Pin the build-system baseline for Flutter Linux releases

- Scope: standalone Flutter Linux and backend Linux Bundle jobs; parent baseline `3db91f69c1c00eecf04f630ba425df91c6fb5544`, Flutter `cebc894cde359a0d366c23d9a3acc75ade7832f2`.
- Evidence: `ubuntu-latest` in the [failed Linux job](https://github.com/songloft-org/songloft/actions/runs/43882625312/job/133353770838) had moved to Ubuntu 26.04. With `libayatana-appindicator3-dev 0.5.94-1build1`, `app_indicator_new` in `tray_manager_plugin.cc:118` failed under `-Werror,-Wdeprecated-declarations`. The previous successful release used Ubuntu 24.04.
- Rule and Done right: pin both Linux release jobs to `ubuntu-24.04`, preserving the compiler warning policy and distribution compatibility baseline. Fixing only the standalone job leaves Bundle builds exposed to latest-image drift. Only runner selection changes.
- Validation: actionlint v1.7.12 passed for both workflows; original log `/tmp/songloft-release-2.13.11-20261116/linux-baseline.log`. Actual Linux release builds are checked separately. Not run: desktop installation and tray interaction; runtime code was unchanged.
- Remote acceptance: the `v2.13.11` [Flutter Linux job](https://github.com/songloft-org/songloft-player-flutter/actions/runs/43887627188/job/133369948089) (source `7fc5a04`) and [Linux Bundle job](https://github.com/songloft-org/songloft/actions/runs/43892661200/job/133389054723) (source `da5d0da`) both actually used Ubuntu 24.04 and built successfully. All four standalone tar.gz/DEB/RPM/AppImage packages are present. Both complete stable-release workflows passed; published versions, commit identifiers, and asset inventories were read back successfully. Logs: `/tmp/songloft-release-2.13.11-20261116/{flutter,backend}-linux-fixed.log`.
- Seen 1× (2026-11-16). Actual pinned-baseline builds and stable publication accepted; desktop installation and tray interaction remain Not run.

### LYNX-FOCUS-001: scroll-view focus delegation can retarget long-form clicks

- Scope: shared Lynx HTML fallback and nested Web plugin frames, baseline `e2bfea9b1b2ccce65176f27e9fa0968dbc14acd9` plus worktree.
- Evidence: pointerdown hit the advanced heading, then scroll-view delegatesFocus selected its first password input and reset scroll; mouseup/click hit an ancestor. Waiting or changing domain blur did not fix it. Removing the host guard caused the new regression to fail in an isolated negative check.
- Rule and Done right: prevent default delegated focus for non-editor mouse presses and blur the current editor; preserve native editor input paths. Synchronize both server/client shim copies and exercise long forms in actual nested frames and fallback. Evidence: miot `docs/en/lynx-migration.md`; all three shim checks pass. Native touch acceptance remains Not run.
- Same-day cover check: the user’s older Docker bridge lacks resourceUrl, leaving all 30 rendered rows without covers. The host update is committed with explicit authorization and retains direct image requests instead of a slower backend/Base64 compatibility relay. UI/plugin source updates cannot replace host updates; record the host actually running in verification.
- Seen 1× (2026-11-16). Host commits explicitly authorized in this round; release/device boundaries are in delivery records.

### ALBUM-001: Interpret track/disc order consistently before pagination

- Scope: album lists, ID queues, scanning and tag contracts; songloft-org/songloft#571, baseline `7180df38176ca7b44c1a7d8cf2b3ec269d35ac7d`.
- Evidence: HTTP defaulted to addition time and Lynx explicitly requested that sort; storing a track number does not make queries sort by it. Restoring the old sorting mechanism fails numeric 1/2/10, multi-disc, pagination and ID regressions.
- Rule / done right: complete-song and ID queries share numeric disc/track ordering before LIMIT/OFFSET; inspect explicit client parameters and queue-completion requests. Migration only adds the field; existing disc tags require reimport. Tag rewriting preserves disc values omitted by older callers. Real SQLite, six-format tags, scanning/reimport and browser list/playback queue evidence: [verification](docs/en/issue-571-verification.md).
- Seen 1× (2026-11-16). Status: implementation and local verification complete; final commits, pushes and CI are in the #571 delivery reply. No stable release or device acceptance.

### CACHE-001: remote cache admission and hits must share source validation

- Scope: external downloads, streamed proxy finalization, remote cache hits and plugin fallback; songloft-org/songloft#570, baseline `6b3f38c923cf15358a1e7156c6290cac9d43b8c2`.
- Evidence: HTTP 200 plus valid audio does not prove a full song was returned. Real 10-second MP3 files persist through both HTTP 200 and 206 under the old-behavior overlay, while playback also bypasses validation through `song.CachePath`. Restoring the old bypasses fails 13 subcases; healthy-audio controls pass.
- Rule and Done right: call the existing `source.Validate` at the shared move boundary and validate hits; evict invalid originals and derivatives and clear the database path. Bind memoized technical metadata to file identity, size and mtime; evaluate current thresholds and expected duration on every hit. Cancellation must not invalidate files. Report plugin validation failures to health metrics and start the existing deduplicated fallback. Real SQLite, HTTP, alternate-source persistence and three race-test repetitions pass; see the [verification record](docs/en/issue-570-verification.md).
- Boundary: background whole-file validation cannot retract an already-streamed initial prompt. Plain URLs have no cross-plugin alternatives; player retries after all sources fail remain separate. macOS/OrbStack arm64, live third-party sources and smart speaker: Not run.
- Seen 1× (2026-11-15). Status: local implementation and validation complete; commit, CI and version availability follow the delivery reply on #570.

### CACHE-002 Share full downloads per song and look up transcode variants by bitrate

- This covers remote-song prefetch, Range playback, and the transcode cache. [songloft-org/songloft#587](https://github.com/songloft-org/songloft/issues/587), baseline `2587f78`.
- In controlled HTTP tests, the old code issued a second full request when prefetch and a streaming cache fill overlapped. After a 128 kbps variant was generated, the directory fallback could also select it for playback at original quality.
- Full cache fills and prefetch share one download per song. A cache fill checks for an existing cached file before downloading. Playback retains origin streaming and Range handling. Base cache lookups select the base file, while transcode lookups match format, bitrate, and the other requested transcode options.
- Seen 1× (2026-11-25). Local verification covers disconnect and retry, two concurrent Range requests, and bitrate checks with real FFmpeg. The reporter's Filen and L06A remain unverified.

### HLS-001: Cross-origin CDN resources need verifiable proxy authorization

- Scope: HLS radio playlists, child playlists, segments/keys/init resources, and redirects; songloft-org/songloft#567, baseline `6115afb969ff1f4b7ced0fbe39d223350adb9e5c`.
- Evidence: an isolated overlay of the old implementation fails regressions for cross-origin child playlists, segments/keys, and different ports. Proxying only same-origin resources leaves the player connecting directly to CDNs. The reporter did not provide the live source URL; local fixture verification is not acceptance of that deployment.
- Rule and Done right: generate HMAC signatures for cross-origin HTTP(S) references found in actual playlists, binding the song ID, current source URL, endpoint type, and complete target URL. Unsigned requests retain origin checks; signatures never bypass private-host checks. Check hosts on entry and every redirect; resolve relative references against the final redirected URL. Three isolated overlays removing signature, entry private-host, or redirect checks are each caught by HTTP regressions. See the [verification record](docs/en/issue-567-verification.md).
- Same-event real-source follow-up: live `currentTime` may start at a nonzero offset, so exceeding a fixed threshold does not prove playback. Here the initial time was already about 54 seconds with zero decoded frames. Correct verification samples both advancing media time and decoded frames: CCTV-1 progressed from 56.883789 to 58.927471 seconds and from 30 to 81 frames; real segment direct/proxy SHA-256 values also matched. See the verification record above.
- Seen 1× (2026-11-14). Status: implementation and local verification complete; see the subsequent #567 delivery record for commit, push, CI, and version availability.

### EVENT-001: Membership events must derive from committed rows

- Scope: playlist service, QuickJS events and SDK, songloft-org/songloft#563; baseline `c686994c13cb4a6611a29ef410b3f13236516158`.
- Rule: batch notifications must use actual IDs from committed chunks, never input lists or pre-rollback counts. Whole-playlist replacement emits only the committed membership difference. Enqueue each operation as a batch so member count alone cannot overflow the actor queue. Idle subscription identity only triggers wakeup; a new VM must register again under current permissions.
- Evidence and Done right: with the old batch method restored through a Go overlay, a real SQLite foreign-key failure reported 501 additions while only 500 committed. Removing notification produced a missing add event; removing reload validation retained a revoked subscription. Fixed service, HTTP, QuickJS lifecycle and larger-than-queue batch delivery checks are documented in the [verification record](docs/en/issue-563-verification.md).
- Same-event follow-up: membership time stays separate from library time; atomic replacement preserves retained rows. Restoring clear/recreate fails the real SQLite timestamp regression. Post-commit favorite invalidations wake long polls; shutdown releases waiters before HTTP draining. Client lessons live in their repositories.
- Seen 1× (2026-11-11). Status: new-feature mechanism validation and reproduction of an existing count defect; pre-commit validation is recorded; commits, pushes and SDK publication follow this batch delivery record.

### COVER-001: Dynamic artwork candidates must not share expired contexts or modification times

- Scope: playlist remote/local artwork fallback, songloft-org/songloft#562.
- Rule: the total remote budget only limits network attempts, never subsequent local candidates. After a dynamic endpoint changes its candidate, the previous file's Last-Modified cannot validate the new file. Thumbnail ETags must include file identity.
- Evidence and Done right: real HTTP timeout regressions added during review returned 404 on both paths before the fix. Switching to a member image with an older modification time incorrectly returned 304. Separating the remote context, continuing local fallback and removing date validation for dynamic candidates makes all cases pass. Logs: `/tmp/songloft-562-review-{before,covers}.log`; see the [verification record](docs/en/issue-562-verification.md).
- Seen 1× (2026-11-11). Status: found and fixed in local review; uncommitted and unreleased.

### COVER-002: Reject local artwork endpoint references before fetching artwork

- Scope: remote song and playlist artwork, baseline `00162dd`. [#579 report](https://github.com/songloft-org/songloft/issues/579#issuecomment-7082650501)
- Evidence and implementation: before the fix, the controlled HTTP fixture received cover requests through relative references, same-instance absolute references, and redirects. Reject known local artwork references at save time and check again before the initial fetch and each redirect. Apply a non-queueing concurrency limit to remote artwork. Tests assert zero outbound requests for rejected targets and verify plugin artwork and local playlist fallback.
- Same-incident timeout follow-up: two visits to the same failed artwork URL initially took about five seconds each. A bounded 30-second failure cache made the second visit return immediately. Ten distinct failed URLs took about five seconds in parallel and an image that responded in 1.5 seconds still loaded. Keep the initial request budget for these cases.
- Seen 1× (2026-11-23).

### TAG-001: Serialize JSON tag references with definition deletion

- Scope: shared playlist tags, songloft-org/songloft#562.
- Same-review follow-up: deletion must also invalidate client playlist metadata and binding caches. Flutter's actual delete interaction and a Lynx QueryClient regression both retain stale `tag:1` before the fix and pass after invalidation. This does not add another independent event.
- Same-review count audit: individual/batch playlist deletion and hiding/restoring must refresh visible-playlist counts in the tag catalog. Cache regressions for all four operations fail before the fix in both clients. Logs: `/tmp/songloft-562-review-counts-*-before.log`.
- Rule: ordinary INTEGER PRIMARY KEY values can be reused. JSON references have no foreign-key protection: serialize deletion, cleanup and binding validation/writes in UnitOfWork. Metadata writes must not restore references from stale objects.
- Evidence and correct implementation: removing cleanup through a Go overlay fails the ID-reuse/stale-write regression, retaining `tag:1`. The actual code passes rollback, system-label, hidden-count and cross-instance backup checks. See [verification](docs/en/issue-562-verification.md).
- Seen 1× (2026-11-11). Local, uncommitted and unreleased; a mechanism regression check, not a new production incident.

### MOBILE-001: Configure a writable temporary directory before initializing an embedded mobile backend

- Scope: `mobile.Start` and services using Go's default temporary directory; songloft-org/songloft#559, baseline `f1c4936d5a6dda299dd26cc3178beb61d5e71dce`.
- Evidence: Android Bundle startup failed with `mkdir /data/local/tmp/songloft-hls-*: permission denied`; Go 1.26 defaults to `/data/local/tmp` on Android. A new regression using a file as an unavailable `TMPDIR` failed during HLS initialization with the old implementation; log: `/tmp/songloft-559-before.log`.
- Rule and fix: before initializing any service, the mobile entry creates sandbox `<dataDir>/tmp` and sets `TMPDIR`; fixing only one `MkdirTemp` call is insufficient. Directory creation failure must return before opening the database. Retain the environment setting after stopping, and let each service remove its own temporary files. See [Bundle path conventions](docs/en/architecture_frontend.md#deployment-modes).
- Done right: Linux amd64 / Go 1.26.0; real SQLite, HTTP health checks, two start/stop cycles, temporary file creation, and HLS directory cleanup passed after the fix. `CGO_ENABLED=0 go test -tags dev,lite ./...`, vet with the same tags, and the frozen export surface check passed. Logs: `/tmp/songloft-559-{after,tests,vet}.log`.
- Remaining validation: mobile `-race -count=3` failed, exposing an existing race between asynchronous plugin manager Start and Close. An isolated old entry with a working system temporary directory also failed under rapid start/stop; evidence: `/tmp/songloft-559-{race,baseline-race}.log`. Plugin lifecycle was not changed. Android/iOS packaging and real devices: Not run (toolchains/devices unavailable).
- Seen 1× (2026-11-06). Status: permission fix and local validation complete; see subsequent #559 replies for commit, push, and CI status; the race remains separate work.

### CI-003: Sequential Android Bundle builds must release runner disk space

- Scope: parent gomobile + Flutter Android release; baseline `299c4254ae4d4dd3b91cbcfa0b82830869d48e6d`.
- Evidence: on 2026-11-04, the [v2.13.8 build](https://github.com/songloft-org/songloft/actions/runs/41826126515) had only 76 MB left during `mergeReleaseNativeLibs`, then failed with `No space left on device`. Successful server/Docker delivery does not prove Android Bundle delivery.
- Rule and fix: remove unused .NET, Haskell and CodeQL toolchains on GitHub-hosted Ubuntu runners; after generating and checking the nonempty AAR, clear Go build/test caches before Flutter. Preserve Android SDK/NDK, Java, module cache and AAR; report disk usage and retain every ABI and JNI check.
- Done right: Fixed revision `d34b8b8a7a720065d13fccf4497785d7fb066d5f`'s [Android job](https://github.com/songloft-org/songloft/actions/runs/41864164882) reclaims about 11 GB, with 96 GB available before Flutter. ARM64/ARMv7/x86_64 APKs, all three JNI checks and frontend/backend patches pass and upload. Remote Quality, local Go tests/vet, 59 script tests and actionlint v1.7.12 pass. Native device execution Not run; this change only manages build resources.
- Seen 1× (2026-11-04). Status: Android build fix verified. The first Apple job was cancelled because GitHub could not allocate a hosted runner; the 2026-11-05 retry passed the entire workflow and published all 41 assets in [v2.13.9](https://github.com/songloft-org/songloft/releases/tag/v2.13.9). Downloaded version metadata and all six Android patch manifests identify `d34b8b8`.

### CUE-001: Successful decoding or Chinese characters cannot identify a legacy encoding

- Scope: external CUE encoding detection, songloft-org/songloft#554; baseline `5a9bed40ec8542acf72f5afb71074a8046245214`.
- Evidence: the reporter's equivalent CP950 / UTF-8 samples produce different albums, artists and all 16 tracks with the old parser. `tag.FixEncoding` accepts GBK output containing Chinese characters even with U+FFFD. A separate regression confirms that the same Big5 input can decode to different GB18030 text without replacement characters, so rejecting replacements alone is insufficient.
- Rule and fix: preserve valid Unicode; compare statistical confidence and candidate margins for legacy input, then separately reject replacement characters and unexpected controls. Undecidable input needs an actionable UTF-8 conversion error instead of silently guessing by decoder order. Reimport must parse successfully before deleting old records.
- Done right: an isolated Go overlay of the old parser makes new parsing and real SQLite persistence regressions fail; the fix passes. A temporary backend's HTTP scan and reimport verify all 16 tracks. Final identities, commands, logs and boundaries: [verification record](docs/en/issue-554.md).
- Seen 1× (2026-11-03). Status: local fix and verification; no commit, push or release.

### CUE-002: The new file needs INDEX 01 to continue a track

- Scope: multi-file CUE scanning, songloft-org/songloft#625. Merge commit `a7d39ef` moves a track without `INDEX 01` to the next file. An HTTP scan of two generated FLACs assigned both tracks to the second file and gave the first track a zero duration.
- Rule and verification: continue the track only when the new `FILE` block supplies a readable `INDEX 01` timestamp before the next `TRACK`, `FILE`, or end of sheet. Tests for all three boundaries and a malformed timestamp fail on the merge commit and pass after the fix. HTTP scans and SQLite checks cover older CUEs with a missing index or a malformed timestamp, an EAC CUE with pregaps appended to previous files, and a standard single-file CUE. Seen 1× (2026-12-07).

### DOC-001: A repository-relative file is not necessarily a documentation-site route

- Scope: parent VitePress pages linking to client verification records, songloft-org/songloft#550; commit `24b05df18c03630968fd0aead904d1f68a349809`.
- Evidence: [Pages CI](https://github.com/songloft-org/songloft/actions/runs/41391858600) reports four dead links. The `../clients/...` files exist in the checkout but lie outside the VitePress documentation root and are not included in its synchronization list.
- Rule and fix: link to a pinned GitHub commit for client documents that are not synchronized. File-existence checks do not replace a full documentation build; retain dead-link validation.
- Done right: replace all four bilingual links with pushed client commit URLs and run `npm run docs:build`; log: `/tmp/songloft-550-delivery-docs.log`. Final local/CI outcomes are recorded in this delivery.
- The fnOS packaging guides in the root READMEs have the same constraint. At `9058e8b`, both READMEs linked to `integrations/fnos/` with relative paths, which became dead links on the generated quick-start pages. Use the appropriate GitHub source link for each unsynchronized guide and verify both generated pages. [Pages CI](https://github.com/songloft-org/songloft/actions/runs/47484138377)
- Seen 2× (2026-11-02, 2026-12-05).

### PLAYLIST-002: Built-in identity protection must not prohibit member ordering

- Scope: playlist song reorder / move / sort and both clients, songloft-org/songloft#550; baseline `71635ae30ec76a6a0a8bf4efa94304fe2276a057`.
- Rule: review identity guards separately from member operations. Permit favorites member position changes while preserving built-in name, type, label, visibility and deletion constraints.
- Evidence and Done right: all 12 new real SQLite / HTTP cases failed with 403 against old code. After the fix, all three endpoints, persisted positions, membership, built-in identity and deletion protection pass. Verify real drags, backend positions and reads after reload for each client rather than extrapolating ordinary playlist behavior. Final identities, logs and device limits: [record](docs/en/issue-550.md).
- Seen 1× (2026-11-02). Status: local fix and verification; no commit, push or release.

### AUTH-001: Distinguish permanent device credentials from signed-in sessions

- Scope: authentication middleware, token management and permanent tokens in both clients; songloft-org/songloft#546, baseline `022a56cebe4b4b6bc1ff7ca043f56d426bddaf71`.
- Risk review, not a production incident: existing `/auth/tokens` returns complete sign-in credentials and originally required only general authentication. Letting a new permanent credential access it would bypass the product boundary requiring an ordinary signed-in session for token management. Protecting only the new creation endpoint is insufficient.
- Rule and implementation: derive credential type from persisted records and propagate it through middleware context. Apply `RequireLoginSession` to both existing/new management and logout routes. Check permanent credentials against the database on every request rather than reusing the JWT validity cache, so revocation affects subsequent requests.
- Done right: real SQLite service/HTTP tests cover Access/Refresh/plugin/permanent credentials, both authentication transports, immediate cross-instance revocation and restart. Removing the session guard in an isolated overlay makes `TestPersonalTokenHTTP` fail with creation returning 201 instead of 403; removing revocation checks makes the lifecycle test accept a revoked credential and fail. Positive and race tests pass. Evidence: `/tmp/songloft-546-negative-{session,revocation}.log`, `/tmp/songloft-546-go-race.log`; final source identities: `/tmp/songloft-546-verification.json`.
- Seen 1× (2026-10-28). Status: identity/revocation boundary validation for a new feature; verify commits, pushes and CI against this batch's delivery record. Device boundaries: [#546](docs/en/issue-546.md).

### CI-002: Read ffprobe packet hashes by field rather than slicing CSV lines

- Scope: video-copy verification in `TestHLSTranscodeRealFFmpeg`; baseline `af5a4b3873ba72e9918ddf661da87ae563448d36`.
- Failure evidence: on 2026-10-27, [Quality](https://github.com/songloft-org/songloft/actions/runs/40443632206) reported `video packet 39 changed` on Ubuntu / FFmpeg 6.1.1; the same old test passed ten times locally with FFmpeg 5.1.7. Its CSV parser kept everything from `SHA256:` to the line end, including subsequent fields. Real source and first-segment packet 39 have the same hash, but the source packet carries an MPEG-TS Stream ID while the final segment packet does not. The [ffprobe 6.1.1 source](https://github.com/FFmpeg/FFmpeg/blob/n6.1.1/fftools/ffprobe.c) prints `data_hash` before side data, making the old comparison depend on output layout.
- Rule and fix: compare compressed payloads through JSON `packets[].data_hash`, preserving packet order, nonempty output, SHA-256 field validation, and equality for every packet. Changes in CSV side metadata do not establish video reencoding. Do not skip the check, relax equality, or change production FFmpeg arguments.
- Done right: Linux amd64 / Go 1.26.0 / FFmpeg 5.1.7; `CGO_ENABLED=0 go test -tags dev,lite ./...`, matching vet, 59 script tests, formatting, and diff checks pass. An isolated Go overlay replacing video copy with libx264 reencoding makes the updated test fail on packet 0 as expected, retaining detection of actual data changes. Logs, tool versions, and version-comparison evidence are under `/tmp/songloft-ci-hls-20261027/`; Ubuntu 6.1.1 and post-push CI results must be checked against the delivered SHA.
- Not run: Safari, real IPTV sources, or physical-device playback. This only corrects test parsing and does not change server playback behavior.
- Seen 1× (2026-10-27). Status: test-compatibility lesson, separate from missing FFmpeg dependencies in CI-001.

### CI-001: Install external tools explicitly in the quality job for media integration tests

- Scope: parent Release/Quality and HLS transcoding tests; songloft-org/songloft#541 and songloft-org/songloft#542.
- Failure evidence: on 2026-10-27, [Quality](https://github.com/songloft-org/songloft/actions/runs/40440501499) for gitlink commit `b4ceafab36c6d6ec6e29df260f95a081f8c0acd5` had no ffmpeg. HLS failure/cancellation/shutdown tests returned “ffmpeg not configured” before contacting the upstream; real media fixtures could not run either, and subsequent packaging jobs were skipped.
- Rule and fix: explicitly install ffmpeg/ffprobe and report both versions before tests using the real tools. Do not mask missing dependencies by adding skips or changing expected status codes. Quality in `release.yml` installs Ubuntu's ffmpeg package.
- Done right: Linux amd64 / Go 1.26.0 / FFmpeg 5.1.7; `CGO_ENABLED=0 go test -tags dev,lite ./...`, matching vet, 59 script tests and actionlint v1.7.12 pass. Go tests reuse the cache for unchanged sources. Logs: `/tmp/songloft-542-quality-{go,vet,scripts}.log` and `/tmp/songloft-542-actionlint.log`. Actual installation, test and packaging status follow GitHub records for the fix commit.
- Seen 1× (2026-10-27). Status: lesson; this change supplies CI dependencies without changing HLS behavior.

### HLS-001: Validate FFmpeg options against the actual input container; successful probing does not prove transcoding works

- Scope: remote video HLS transcoding, songloft-org/songloft#541; baseline `041d34d7e9387b60ed8126022071f731a7268aa6`.
- Failure evidence: on 2026-10-26, the initial implementation included the HLS demuxer option `-allowed_extensions ALL` in every input command. ffprobe successfully inspected a real H.264 + MP2 TS source, but ffmpeg failed before the first segment with `Option allowed_extensions not found`. Restoring this option through an isolated overlay made `TestHLSTranscodeRealFFmpeg` fail for the same reason in 0.41 seconds; log: `/tmp/songloft-541-negative-demux.log`.
- Rule and fix: keep demuxer-specific options out of shared input arguments. Preserve allowed media suffixes in gateway resource URLs and apply common protocol/container restrictions; ordinary TS input does not need HLS-specific options. Tests execute both direct TS and master-playlist → media-playlist → TS input paths.
- Done right: Linux amd64 / Go 1.26.0 / FFmpeg 5.1.7; unchanged per-packet video SHA-256 hashes, AAC-LC stereo 48kHz output, rolling windows, session reclamation, targeted race checks, and real backend HTTP verification passed. Log: `/tmp/songloft-541-race-complete.log`; actual child-process and temporary-directory reclamation: `/tmp/songloft-541-smoke-rln_xh54/result.json`. A second overlay removing session ownership checks failed as expected because another client could read the session; log: `/tmp/songloft-541-negative-owner.log`.
- Not run: iPhone Safari, the reporter's actual IPTV source, or physical devices on other systems. Backend/media checks do not replace device playback acceptance.
- Seen 1× (2026-10-26). Status: lesson; main-repository backend implementation and verification complete; release and Safari acceptance follow subsequent evidence on #541.

### PLAYLIST-001: Check built-in playlist display preferences separately from hidden-song semantics

- Scope: home favorites cards, client menus and server playlist visibility, songloft-org/songloft#532.
- Failure evidence: on 2026-10-21, the [initial reply](https://github.com/songloft-org/songloft/issues/532#issuecomment-6308512268) applied an ordinary playlist's hide action to built-in Favorites / Radio favorites. Actual Web screenshots showed only pinning in the Favorites menu; Flutter/Lynx menus and `/playlists/{id}/visibility` explicitly protect built-in playlists. A [correction with screenshots](https://github.com/songloft-org/songloft/issues/532#issuecomment-6309354674) was published.
- Rule: check object identity guards, the actual menu and backend restrictions before explaining an operation. An ordinary object's call path does not establish availability for built-in objects. Trace consumers of `hidden` when designing home display: song queries exclude songs in hidden playlists by default, so home-card visibility needs a separate preference.
- Done right: after user approval, both clients gained independent home display switches stored locally per server and account. Identification uses built-in IDs plus `built_in`; membership and labels do not change. Tests, actual browser checks and Not run items are recorded in [Flutter](clients/player-flutter/docs/en/issue-532.md) and [Lynx](clients/player-lynx/docs/en/project/issue-532.md), bound to their worktrees without claiming native-device or released-version validation.
- Seen 1× (2026-10-21). Status: lesson; implementation and validation complete. Commit, CI and version status follow the #532 reply and delivery validation record.

### Bind clipboard approval to the plugin page that requested it

- For [songloft-org/songloft#647](https://github.com/songloft-org/songloft/issues/647), the shared bridge regression failed on the old script because it lacked `host.readClipboard`. New tests cover calls without a tap, older WebViews without `navigator.userActivation`, unique markers for separate documents, and withholding text when the requesting page is no longer active.
- The host reads the clipboard after user approval. Lynx checks the requesting document when delivering its reply because the WebView can navigate while delivery is queued. Older WebViews accept a trusted click while it is being dispatched. Seen 1× (2026-12-21).

### Cover the public plugin SDK entry points for new host methods

- Scope is [songloft-org/songloft#599](https://github.com/songloft-org/songloft/issues/599), with parent baseline `2b7fa6d` and toolchain baseline `841bf8e`.
- Both clients supported generic bridge calls. Direct calls to the injected `player.openPlayer()` and `player.openQueue()` failed because the methods were missing. The new regression ran the actual `common.js` and failed with `is not a function` before the wrappers were added.
- Check host dispatch, the injected script, and both SDKs’ public exports. Verification covered WebView and iframe responses, Lynx reply acknowledgements, host error propagation, and imports from the built ESM, CommonJS, and native Lynx entry points.
- Seen 1× (2026-11-28).

### JSPLUG-002: SDK methods can exist while the host transport remains unavailable

- Scope: Flutter / Lynx / iframe host bridges in shared `internal/jsplugin/assets/common.js`; no linked Issue, baseline `32ca05ccab18a68133ab1ccb776460610c835726`.
- Evidence: On 2026-10-20, the old availability/dispatch logic only recognized Flutter callHandler and iframe transport. A native top-level Lynx WebView therefore appeared hostless even with business dispatch implemented. Actual-script regressions against an isolated old asset failed 5 cases while the 2 Flutter/iframe cases passed.
- Rule and fix: Wire actual Android `LynxWebViewBridge`, iOS `webkit.messageHandlers.nativeApp` and HarmonyOS `LynxJSBridge` entry points, then verify correlated success/error replies, timeout cleanup and state unsubscription. Mocking dispatch alone cannot establish SDK availability; check native shells, shared assets and client dispatch separately.
- Done right: In the uncommitted tree, `node --test scripts/tests/plugin-client-bridge.test.mjs scripts/tests/plugin-theme-appearance.test.mjs` passes 9 tests; `go test ./internal/jsplugin` passes. Full Lynx interfaces, actual store-plugin checks and platform boundaries appear in its `docs/reference/plugin-client-sdk.md`. Only embedded native URLs carry the transport marker; external-browser URLs omit it.
- Not run: iOS/HarmonyOS compilation and native cookie-store acceptance on all three platforms; controlled message endpoints do not replace native-page acceptance.
- Seen 1× (2026-10-20). Status: lesson; not committed, pushed or released.

### JSPLUG-001: Never advance resident-plugin async chains on a fixed polling period

- Scope: the background timer goroutine in `internal/jsplugin` and the async wake channel in `internal/jsruntime`, affecting every resident JS plugin. Failure instance: [songloft-org/songloft-plugin-miot#119](https://github.com/songloft-org/songloft-plugin-miot/issues/119).
- Failure evidence: on 2026-10-20, `runTimerProcessor` at baseline `7c9f9f341865514d8e606bdb90e01ac92e148208` used a fixed 500ms ticker, so every await continuation in a chain detached from `ExecuteJS` waited for the next tick. The reporter's [log](https://github.com/songloft-org/songloft-plugin-miot/issues/119#issuecomment-6281088024) shows `first_content_ms=1022` but `speech_dispatch_ms=9499`. In the same round, real `doHTTPRequest` round-trips on the Go side were 848/294/103/245ms, while the matching JS-side observations landed at 43.652/44.151/47.145/47.644 — all on the 500ms grid. The new `TestTimerProcessor_BackgroundChainIsNotPumpBound` fails against the old implementation isolated through an overlay, advancing only 4 of 10 hops in 2 seconds.
- Rule and fix: wake the pump goroutine immediately on `asyncSignal`, otherwise sleep until `GetNextTimerDeadline`, and fall back to 500ms only when neither applies. A `minWakeInterval = 10ms` floor keeps expired timers from spinning while a long request holds the VM lock. `executeInEnv` must `signalAsync` on return: timers a plugin registers during that call (`onInit` starting a background poll, `onHTTPRequest` deferring work with `setTimeout(fn, 0)`) are invisible to a pump goroutine that is already asleep. When investigating plugin latency, align host-side network timestamps with JS-side observations first; a difference that lands on a fixed grid is the pump period, not a slow upstream.
- Done right: Linux amd64 / Go 1.26.0 / Node 26.5.0, baseline `7c9f9f341865514d8e606bdb90e01ac92e148208` plus this uncommitted worktree. `make check` (gofmt, `go vet`, full Go tests) passes; the new regression passes at `-count=20` and at `-race -count=5`; restoring the fixed-ticker implementation through `go test -overlay` fails as expected (4 of 10 hops in 2 seconds). Logs: `/tmp/songloft-119-20261020/go-{before,after,race}.log`. Do not invoke the plugin while the regression waits: `InvokeHTTP` runs through `ExecuteJS`, whose own event loop would drain the chain on the pump goroutine's behalf and mask the regression. Bound elapsed time against a fraction of the old polling grid rather than the VM's actual speed, which is what keeps the assertion stable under `-race`.
- Not run: real speakers and long-running behavior; the end-to-end latency gain is inferred from logs and was not re-measured on a device. The plugin-side companion change is MIOT-011 in the submodule.
- Seen 1× (2026-10-20). Status: lesson; real-device confirmation and release verified separately.

### DOCKER-001: Select upgrades for the running architecture and reject execution failures before replacement

- Scope: Docker online/upload upgrades and base-image recovery at startup, songloft-org/songloft; no associated Issue.
- Failure evidence: on 2026-10-19, baseline `341b49695b3a7763c2ead5e5b43f228d0dcbd3de` hardcodes the download suffix to `linux-amd64`, selecting the wrong asset for ARM images. `TestBinary` / `ValidateBinary` ignore every execution error except timeouts. Regressions against the isolated old implementation fail for wrong architecture, HTML, truncation, nonzero exit and missing version output. Linux amd64 Docker reproduces the failure with a local file whose ELF machine was changed: the upgrade reports success, replaces the executable, then enters a restart loop. Under `set -e`, printing the broken executable's version exits the entrypoint before its unknown-version recovery branch.
- Rule and fix: use the running program's `runtime.GOOS/GOARCH` to match Release asset names `linux-amd64/linux-arm64/linux-armv7`, retaining the base image's full/lite selection. Before replacement, check ELF machine/class and require a successful `-version` command containing a Songloft version. Online and confirmed upload upgrades share validation; failed validation does not back up, replace or restart. The entrypoint distrusts failed version commands and allows recovery to continue after diagnostic failures.
- Done right: this uncommitted worktree, Linux amd64 / Go 1.26.0; `CGO_ENABLED=0 go test -tags dev,lite ./...`, `go vet ./...` with the same tags, focused `CGO_ENABLED=1 go test -race` and all 52 `node --test scripts/tests/*.test.mjs` checks pass. Service tests cross-compile for arm64 and armv7. Actual Docker checks reject wrong-architecture/HTML files with the old executable's hash unchanged and zero restarts, complete valid lite upgrades both as root and with PUID/PGID=1000, verify the new process version, and recover a broken executable from the base image. Docker Chrome signs in and clicks Settings → About & Updates → Upgrade; the full server restarts once, reports the target commit, and its executable SHA-256 matches the candidate. Reloading shows Up to date.
- Evidence: `regression-{before,after}.log`, `entrypoint-{before,after}.log`, `backend-tests.log`, `vet.log`, `race.log`, `scripts.log`, `docker-results.json`, `browser-result.json`, `browser-upgrade.png` and `validation.json` under `/tmp/songloft-docker-upgrade-20261019/`. The old entrypoint fails two new recovery checks; the fixed version passes. Downloads use a local GitHub proxy fixture, not production release assets.
- Not run: physical ARM devices, running ARM containers, formal release or remote CI; suffix coverage and cross-compilation do not replace actual ARM upgrades. Existing broken instances can stop the container, preserve the database, rename the data volume's `songloft` executable as a backup, and start again to initialize from the image's base binary.
- Seen 1× (2026-10-19). Status: lesson; formal release and physical ARM acceptance are tracked separately.

### WEB-001: A SharedArrayBuffer dependency does not prove that the page requires cross-origin isolation

- Scope: evaluating embedded Lynx Web for the full server build, songloft-org/songloft and songloft-org/songloft-player-lynx; no associated Issue.
- Evidence: on 2026-10-16, parent `d59b12e373525e5dea546ba6531931a01af42c8e`, Lynx `9ced2b895376dfc829895100db70530bf8ac4426`. The initial investigation followed deployment documentation and CORP comments, incorrectly treating the RPC library's synchronous SAB branch as a startup requirement. All 33 internal endpoints in web-core 0.23.1 are asynchronous. Docker Chrome 121 completes login, real media playback/seek/pause/track changes, backend favorite persistence and session restoration on reload over LAN HTTP, localhost subpath and HTTPS without COOP/COEP; SAB is undefined in the document and both Workers.
- Done right: inspect actual endpoint calls and exercise real browser actions without a secure context, isolation headers or SAB. Combine screenshots with media time and backend state rather than deriving deployment requirements from dependency symbols. HTTPS certificate errors were ignored only within the test browser session; the test CA separately verifies the TLS chain. System trust was unchanged. Evidence: `rpc-audit.json`, `logs/*-final.json` and `screenshots/` under `/home/hanxi/work/songloft-review/lynx-full-20261016/`.
- Not run: Firefox, real Safari, either plugin engine and long background operation. Core-flow acceptance does not prove every browser/plugin is independent of SAB. Clipboard and Wake Lock secure-context requirements remain separate.
- Follow-up: after accepting the preview, the user authorized the default switch, commits and pushes. The build separates parent/client tags, SHAs and metadata, explicitly applies engine patches, rejects test-bridge artifacts and precompresses bundles/WASM. Embedded HTML gains a Go-replaceable base tag; the old script fails the new regression. Local checks pass 3543 Lynx tests, 84 release checks, the full backend suite and 42 script checks, plus 19 real root/subpath actions and legacy-bookmark startup. Evidence: `/home/hanxi/work/songloft-review/lynx-default-20261016/`. Final commits, CI and dev artifacts require acceptance for the same SHA.
- CI follow-up: the client archive verifier mistook the base tag for an asset. Actual package/archive/verifier regressions and HTMLParser fix pass 87 release checks. Only the parent enables the base through `--go-embed`, preserving subdirectory deployment for raw embedded static archives. See [Lynx WEB-001](clients/player-lynx/LESSONS.en.md). Old builds are cancelled and acceptance follows the latest gitlink; cancellation is not success.
- Seen 1× (2026-10-16). Status: lesson; the same incident does not increment Seen. No stable tag.

### SORT-001: Generate shared pinyin keys before playlist pagination

- Scope: playlist song pages, playback-position ID lists and permanent name sorting, songloft-org/songloft#524.
- Failure evidence: on 2026-10-15, baseline `cffffe39a05f32df6651e3e47acefb4692b8b533` ordered text directly in SQLite's binary order, producing jumps between Chinese initials and grouping English by case. New title/artist/album regressions fail in both directions on the old implementation. An isolated overlay of the old filters.go also fails the permanent name_asc/name_desc regressions. Logs: `/tmp/songloft-524/{before,permanent-before}.log`.
- Fix: this working tree registers a deterministic SQLite pinyin-key function that preserves non-Chinese characters and ignores case and surrounding whitespace. The shared order builder uses it before LIMIT/OFFSET, retaining same-direction position ties. Polyphones use dictionary default readings, without contextual phrase recognition. Both clients rename the playlist “Title” menu to “Song name”.
- Done right: real in-memory Repository regressions cover mixed simplified/traditional Chinese and English, case/homophone ties, four concatenated pages, search, numeric/custom order; two file-database connections verify function registration. Full backend tests/vet, focused race tests and eight real HTTP scenarios pass. A single local sample of 30,000 synthetic songs takes about 344ms for a middle page and 263ms for all IDs, with matching order; this is not a performance guarantee. Evidence: `/tmp/songloft-524/{backend-focused,race,perf}.log`, `api-result.json`.
- Seen 1× (2026-10-15). Status: lesson; Android hardware acceptance and release status require separate verification.

Both clients pass Chinese/English 390px browser checks for name order in both directions, artist sorting, backend preference persistence and re-entry restoration, with no page exceptions. Evidence: `/tmp/songloft-524/{flutter-browser,lynx-browser,validation}.json`. Browser checks do not replace Android hardware acceptance.

### PLUG-001: Check version comparison at every plugin update entry

- Scope: plugin manifest validation, server update checks/install, Flutter/Lynx catalogs, and GitHub discovery.
- Evidence: on 2026-10-14, preparing a patch for [songloft-org/songloft#495](https://github.com/songloft-org/songloft/issues/495), checking only the builder and host led to a proposed `v2026.10.14.1`. The user's request to inspect the complete update chain exposed inconsistent entry rules. At parent `6b050ff34c52f8140063e373319692814b030ec0`, builder/host manifest patterns accept four components and `CompareVersion` compares each component. Real Repository + HTTP fixture checks successfully install `2026.10.14 → 2026.10.14.1` through `CheckUpdate` and non-forced `DownloadUpdate`. Published server v2.13.1 uses the same comparison implementation.
- Limitation: Flutter `a0b2ae17194dd0a1acdaa7c0050ca4681e119c07` and Lynx `9a92929f5f33efdefecc1a01632cb8270ebdc59b` catalog comparisons recognize a fourth component, but GitHub discovery uses `comparePluginVersions` / `compareStableVersions`, which strictly accept three. Four-component comparisons return unknown and omit update prompts. This does not mean every plugin update fails or that every entry supports the format. Tags may start with `v`; manifest `version` must omit it.
- Done right: execute actual Go manifest/check/download/install paths and both clients' source comparison functions. Three-component `2026.10.15` is recognized as newer by these entries and is used for this release without changing native application update protocols. Evidence: `/tmp/songloft-495-20261014/version-upgrade-probe.log`, `version-probe_test.go`, and `client-version-probe.dart`. The temporary Go test is removed; product code is unchanged.
- Rule: check every relevant update entry before introducing a version format. Distinguish accepted packages from UI update prompts; date/semver wording is not actual validation. Do not relax native application update protocols merely to change plugin comparison.
- Follow-up fix: the user requested automatic four-component date releases. Flutter/Lynx GitHub discovery now uses plugin-specific three/four-component comparisons; native application and minimum-host comparisons remain restricted to three components. Regressions cover `.9 → .10`, day rollover, three components equaling `.0`, update buttons, and matching package installation requests. The old Lynx discovery page shows Reinstall in the new interaction test; the fix displays the update version.
- Migration rule: existing `2026.10.15` equals `2026.10.15.0`, so migration begins at `.1`. Retain that prefix until the Beijing date catches up; the next new date begins at `.0`. Builder/Go support does not automatically update discovery behavior in older clients.
- Not run: the complete historical client release matrix and physical-device installation. Interaction regressions do not prove installed older clients prompt for four-component updates.
- Seen 1× (2026-10-14). Status: lesson; current source comparisons for four-component plugins are unified, with historical-client boundaries retained.

### FLOW-001: Proactively deliver an Issue reply draft for approval after pushing its fix

- Scope: development delivery and Issue communication in the parent and child repositories.
- Failure: on 2026-10-13, the fix for songloft-org/songloft#495, [songloft-org/songloft-plugin-miot@1cb1b52](https://github.com/songloft-org/songloft-plugin-miot/commit/1cb1b5214612e9fe611e8d8c61bfa47d5fc2f579), was pushed, v2026.10.14 was published, and the parent was updated at [540bf0c](https://github.com/songloft-org/songloft/commit/540bf0c76f87f08ba54dec1573cf9922126ad68c). Delivery omitted a prepared, visible Issue reply draft. Only after the user asked was the reply explicitly arranged, causing extra exchanges.
- Fix: the current uncommitted workflow update requires AGENTS, AI workflow, and dev-flow to proactively show the complete draft, target Issue, and specific comment approval action after pushing; existing applicable comment authorization permits direct posting. Update drafts as CI/release results change, with separate authorization for comments and closure.
- Done right: after the user explicitly requested the reply, the release update was [posted and read back](https://github.com/songloft-org/songloft/issues/495#issuecomment-6147071915), stating the available version, actual validation, and device/duration acceptance limits. Subsequent practical validation of the new “proactive draft → approval → posting” workflow remains pending; the late reply does not establish that complete flow.
- Seen 1× (2026-10-13). Status: incorporated immediately at the user's explicit request into [Linked Issue Replies](docs/en/ai-development.md#linked-issue-replies), without waiting for the occurrence threshold.

### TEST-001: Check background file writes when temporary directory cleanup fails

- Scope: Go plugin lifecycle, asynchronous bytecode caching, and test temporary directories.
- Rule: do not dismiss `TempDir RemoveAll: directory not empty` as an environment problem or hide it with a delay. Check the ordering of test completion and background disk writes. A successful rerun establishes that attempt's result, not a lifecycle-race fix.
- Failure: on 2026-10-14, the parent gitlink commit [`405e8a0`](https://github.com/songloft-org/songloft/commit/405e8a0f2697bac53c3311567fdca025256335df) for songloft-org/songloft#518 failed during `TestManager_ReloadPlugin` cleanup in the [first CI attempt](https://github.com/songloft-org/songloft/actions/runs/38526078645/attempts/1). Logs show manager closure before `bytecode cached`. This batch changed client gitlinks without changing Go source.
- Investigation and handling: `JSService.Load` compiles and writes bytecode asynchronously, and shutdown does not join that disk write. Evidence points to a race between background writes and temporary directory cleanup. At the same SHA, local `CGO_ENABLED=0 go test -tags dev,lite ./internal/jsplugin -run '^TestManager_ReloadPlugin$' -count=30` passed; rerunning failed jobs passed Quality. Logs are in `/tmp/songloft-518-{parent-ci-failed,reload-repeat}.log`. This batch does not fix that background-task lifecycle; a deterministic regression and shutdown wait remain follow-up work.
- Done right: retain the first failure, actual SHA, and rerun result. A lifecycle fix should verify that no cache writes occur after shutdown returns, then clean the temporary directory. Do not treat one successful rerun as proof of repair.
- Follow-up evidence: v2.13.2 at `c2ecbf9f924528b75106daa56f1cfe087f91377f` failed in `TestManager_ReloadPlugin` on the [first Release attempt](https://github.com/songloft-org/songloft/actions/runs/38605138465/attempts/1) and `TestIdleWakeup_HTTPRequestReloadsEvictedPlugin` on the [second attempt](https://github.com/songloft-org/songloft/actions/runs/38605138465/attempts/2). Both logs show `bytecode cached` after shutdown and temporary directory cleanup failure. Investigation on 2026-10-15 confirmed that this SHA still compiles and writes the cache in an unjoined goroutine in `JSService.Load`; neither `Stop` nor `Manager.Close` waits for the cache task. This is further evidence of the same unresolved lifecycle problem, not another independent occurrence. Logs: `/tmp/songloft-run-38605138465-{attempt1-failed,failed}.log`. This investigation did not implement a fix or rerun CI.
- Fix and validation (2026-10-15): this change registers a cache-completion channel under the `JSService.Load` lock and closes it when the background task exits. `Stop` waits without holding that lock for compilation and disk writes before lifecycle cleanup, so unloading, reloading, and manager shutdown also wait. `TestBytecodeCache_ShutdownWaitsForCompletion` blocks the real cache task with a logging barrier and covers stop/unload/close. Loading the old `service.go` through an isolated Go overlay makes all three cases fail because shutdown returns early; the fix passes all three. Linux amd64 / Go 1.26.0 / Node 22.17.1, baseline `3bbea95fa9eba7519eed1e4e000123923d78e3b4` plus this working-tree change: `CGO_ENABLED=0 go vet -tags dev,lite ./...`, `CGO_ENABLED=0 go test -tags dev,lite ./...`, and `node --test scripts/tests/*.test.mjs` all pass. The new regression and the two previously failing tests pass 30 repetitions, and the same group passes with `CGO_ENABLED=1 go test -race -tags dev,lite`. Evidence: `/tmp/songloft-cache-{before,regression,repeat,all-tests,vet,scripts,race}.log`. Not run: native-device validation; no client or API changes in this fix.
- Seen 1× (2026-10-14). Status: lesson; this commit fixes the cache-task shutdown wait. Verify remote builds separately at the same SHA.

### TEST-002: Synchronize request readiness and callback completion in concurrent-event regressions

- Scope: Go / QuickJS integration tests for inbound WebSocket events during suspended HTTP requests.
- Failure: on 2026-10-15, the pointer commit `8252cb762e8363283a860c3a091748a0aadb4b02` for songloft-org/songloft#520 returned an empty event list in `TestInboundWebSocketHostEventDeliveredDuringHTTPRequest` on the [first CI attempt](https://github.com/songloft-org/songloft/actions/runs/38670932842/attempts/1), without runtime changes in this batch. Local `CGO_ENABLED=0 go test -tags dev,lite ./internal/jsplugin -run '^TestInboundWebSocketHostEventDeliveredDuringHTTPRequest$' -count=30` reproduced the same failure. A fixed 100ms sleep assumed the HTTP handler had reset its list, followed by a 500ms response timer; neither actual request start nor the close callback was synchronized.
- Rule and fix: establish ordering through WebSocket `socket-ready` / `http-started` messages, then resolve the HTTP Promise after the close callback records its event. Go read/request deadlines bound failures; delays do not provide synchronization. Only the test changes, not runtime code.
- Done right: the corrected test passes 30 repetitions, `CGO_ENABLED=0 go test -tags dev,lite ./...` and `go vet -tags dev,lite ./...` pass. An isolated Go overlay removing close-event recording makes the test fail as expected with only `message:ping`. Baseline `9b5ffd96cdd156cfd12b170a6df02eff5aa0f5f1` plus this test working tree, Linux amd64 / Go 1.26.0; logs: `/tmp/songloft-520-followup/parent-{ci-failed,websocket-repeat,websocket-fixed,websocket-negative,tests-fixed,vet-fixed}.log`. Check the final commit and CI separately at the corresponding SHA.
- Seen 1× (2026-10-15). Status: lesson.

### DOCS-001: Fix the automatic sidebar scan root and explicitly exclude dependencies

- Scope: automatic sidebars and LLM documentation indexes configured in `docs/.vitepress/config.mts`.
- Evidence: on 2026-10-15, baseline `8252cb762e8363283a860c3a091748a0aadb4b02` used `path: '.'`; starting from the repository root included submodules and dependencies, returning 7,497,742 bytes from the live `/@siteData` endpoint. Building from `docs` also emitted `No matching file found for sidebar link` because `node_modules` was not excluded by default.
- Rule and fix: plugin 1.7.0 uses `join(process.cwd(), path)`, not `resolve`, so an absolute path cannot be passed directly. Locate docs through the config's `import.meta.url`, then make that path relative to the current directory. Recursion only uses the explicit `ignoreList`, so include dependency, build, static-resource, and original default exclusions instead of suppressing warnings.
- Done right: `node docs/node_modules/vitepress/bin/vitepress.js build docs` from the repository root produces zero missing-sidebar-link warnings; starting dev from `docs` reduces site data to 95,743 bytes. Docker Chrome exercised Chinese/English sidebars, language links, and the mobile menu against both dev and built output; all 66 captured sidebar links returned HTTP 200. Evidence: build logs, runtime data, browser records, and screenshots in `/tmp/songloft-sidebar-WVrz5I/`.
- Limits: the chunk-size warning remains. Config edits triggered a plugin hot-restart failure with duplicate MiniSearch indexes; cold-start verification passed, and this change does not fix hot restart. Not run: unit tests and type checks; validation used builds and actual runtime behavior.
- Seen 1× (2026-10-15). Status: lesson; scan-scope fix is in this uncommitted worktree.

### RELEASE-001: Cross-repo releases must push child tags first, land gitlinks second, and release the parent last

- Scope: `scripts/release-all.sh`, the unified `bump-version.sh` contract across three repos, and parent gitlink commits.
- Rule: the parent bump script requires a clean worktree, so both submodule pointers must land in a dedicated commit first; that commit must be pathspec-limited (`git commit -m ... -- clients/player-flutter clients/player-lynx`) or staged/unrelated changes get swept in. Chain parsing depends on the fixed contract "last stdout line = v<version>, logs on stderr".
- Evidence: on 2026-10-15, baseline `9d008b8`. The three legacy scripts differed (Flutter allowed tag overwrite, the parent had no preflight) and could not be orchestrated safely. After aligning all three to the Lynx strict contract, `scripts/tests/release-all.test.mjs` (local bare remotes + stubs) locks the ordering, dirty-tree abort, stop-on-failure, dry-run zero writes, and gitlink isolation; `scripts/tests/bump-version.test.mjs` covers preflight and the `--no-push` local path. Lynx's existing `pnpm run test:release` passes 77 tests.
- Done right: real-repo `--dry-run` verified all three plan outputs and the preflight (a dirty submodule is rejected before any release script runs). Pushing tags triggers each CI and is a separate release action; this entry does not establish the real publication chain.
- Same-day interaction evidence: the orchestrator at `190c32c1768a88678edea3de5b1b94c40108c95d` captures stdout, while Lynx `0de993ff272ee29df96c8401b46df56256646438` wrote plans/prompts there and returned 0 on Enter cancellation, allowing later steps to proceed. All 5 new Lynx stream/cancellation checks and 9 orchestrator version-output checks failed against the original implementations. This worktree moves Lynx prompts to stderr, returns 1 on cancellation, and validates all three returned versions. All 31 parent script tests and 81 Lynx release-tool tests pass; a PTY with actual command substitution verifies Enter cancellation and yes creating only a local release. Logs: `/tmp/songloft-release-{all-before,lynx-before,parent-suite,lynx-suite}.log`; terminal evidence: `/tmp/songloft-release-terminal-result.json`. Same-day Seen remains unchanged. No actual release was run in this task.
- Seen 1× (2026-10-15). Status: lesson.

### RELEASE-002: Base changelogs on the previous published stable release, not merely a tag

- Scope: the parent Release workflow's comparison range, `CHANGELOG.md`, and GitHub Release notes.
- Failure evidence: on 2026-10-15, v2.13.2's [Release](https://github.com/songloft-org/songloft/actions/runs/38605138465) failed Quality but left its tag. The [successful v2.13.3 release](https://github.com/songloft-org/songloft/actions/runs/38693348336) still selected v2.13.2 as its baseline, omitting all 66 eligible commits in v2.13.1..v2.13.2 (another 5 non-conventional commits were filtered by configuration). The code was already included in v2.13.3; the omissions affected the repository changelog and online notes.
- Rule and fix: this worktree paginates the Releases API and selects the highest reachable three-component version that is published, non-draft, and non-prerelease, excluding the current tag and tags pointing to HEAD. API failures abort; only the absence of an eligible stable release permits falling back to the first commit. Restore the omissions under v2.13.3 and correct its comparison to v2.13.1...v2.13.3 without presenting the failed v2.13.2 as published.
- Done right: baseline `c31806ad51483d7e3c67b6016ed3dd463ecef501` plus this worktree, Linux amd64 / Node 22.17.1. The original implementation fails 6 of 7 actual-workflow-step regressions, with the first explicitly selecting v2.13.2 incorrectly. The fix passes all 7 and the full 38 script tests, actionlint v1.7.12, Prettier, and `git diff --check`. Real read-only queries return v2.13.1 for v2.13.3 and v2.13.3 for dev. Commit-set comparison confirms exactly 80 entries without duplicates or omissions. Logs: `/tmp/songloft-changelog-{regression-before,regression-after,scripts,actionlint}.log`.
- Not run: full backend tests, platform builds, and remote workflow execution; this task changes only release scripts and documentation, and the worktree remains uncommitted/unpushed.
- Seen 1× (2026-10-15). Status: lesson.

### RELEASE-003: Exclude release rehearsal checkouts when generating Swagger

- Scope: backend `make swagger` and its caller `scripts/bump-version.sh`.
- Evidence: on 2026-11-21 at backend baseline `6899aaf`, `swag init` recursively scanned full rehearsal checkouts under `tmp/agent-*/` and reported `cannot find models.ErrorResponse` during the release. Generation succeeded at the same baseline in an isolated checkout and the release continued at tag `v2.13.13` (`57a9f6b`).
- Done right: run the release command from a clean checkout when rehearsal copies are present in the workspace. Running `swag init --exclude tmp -o <output-directory>` in the original workspace generated `docs.go`, `swagger.json`, and `swagger.yaml` that matched the release tag byte for byte.
- Seen 1× (2026-11-21). Status: lesson.

### BACKUP-001: Check both client validation directions when upgrading backup versions

- Scope: shared playlist backup contract and Lynx Web data management; parent baseline `2326b38`, Lynx `1de4735`.
- Evidence: the server exports `BackupVersion = 2` and accepts v1/v2; Lynx `data-transfer.ts` accepts only v1 in `validateBackup`, used for import files and export responses. Node 22.17.1 transpiled and ran the actual `jsonMultipart` and `PlaylistBackupApi.exportBackup` with fixture transport: both v1 paths pass, both v2 paths throw `invalid_json`. Evidence: `/tmp/songloft-doc-sync-backup-probe.{cjs,json}`; this is not browser or live-server end-to-end validation.
- Rule and Done right: check server export/import, client pre-upload validation and post-download validation when upgrading a format. Map cross-instance tags by name; do not manually change version numbers. At the user's request, validation now accepts v1/v2. Three v2 regressions fail on old code; all 28 focused checks pass after the fix. A real Web download was imported across two temporary backends: tag ID 1 remapped to 2 with correct song/playlist references. v1 succeeds; v3 is rejected before upload. Evidence: `/tmp/songloft-backup-v2/roundtrip.json`; full checks: [client verification](https://github.com/songloft-org/songloft-player-lynx/blob/main/docs/en/project/backup-v2.md).
- Seen 1× (2026-11-15). Status: compatibility repair and actual browser acceptance complete, uncommitted/unreleased; this follow-up does not increment Seen.

### BACKEND-001: Wait for HTTP listener registration before parent-exit cleanup

- Scope: the desktop Bundle child process and `internal/app.App.Start`.
- Evidence: source review on 2026-11-18 found that parent-stdin EOF can arrive before `App.Start` creates the `http.Server`. If the exit goroutine calls `Shutdown` first, it closes the database and `Start` may then begin listening, leaving an unusable orphan service.
- Rule and fix: begin reading the parent pipe before app initialization, but defer exit cleanup until the HTTP server has registered its listener and entered `Accept`. `StartWithReady` and `readyListener` put the signal after the server tracks the listener; the existing `Start` contract remains intact.
- Done right: Go source is gofmt-formatted, and the EOF → ready callback → `Shutdown` order can be reviewed in source. Not run: Go tests, build, or a host-crash/startup race process check.
- Seen 1× (2026-11-18). Status: lesson; cross-platform process verification remains for final acceptance.

### Clear SSE write deadlines after each frame

- Scope: Go SSE responses for songloft-org/songloft#600, main repository baseline `a0849e5`.
- Evidence: On 2026-11-30, a live HTTP test left a 10-second write deadline active until the 15-second token check. After revocation, HTTP/1.1 could not write its terminal chunk, and the client received `IncompleteRead`.
- Fix and Done right: Clear the deadline after each write and flush. Rebuild the lite backend, subscribe using a personal access token, then revoke it. The stream reached a clean EOF at the next token check.
- Seen 1× (2026-11-30). Status: Fixed and retested in the working tree.

### AUTH-002: Use the original request's credentials for cross-server cleanup

- Scope: Lynx media player sessions and shared request authentication, songloft-org/songloft#600.
- Review finding: a server change updates local credentials before its API URL. An old registration can complete in that interval and use the global cache to send the new server's token to the old server.
- Fix and verification: suspend session-bound requests before switching. Use the authorization header from the original registration for cleanup. Regression tests switch servers while the registration and refresh responses are pending, then check the cleanup destination and the new server's credentials.
- Seen 1× (2026-11-30). Status: fixed in the working tree.

## Entry Format

```text
## Stable ID: one-sentence rule
Scope: repository/module/platform
Failure: owner/repo#number, commit SHA, date, behavior and impact
Fix: commit SHA, validation object and observed outcome
Done right: successful example and evidence; pending if unavailable
Seen N× (YYYY-MM-DD, YYYY-MM-DD)
Status: lesson / promotion candidate / promoted (authoritative destination)
```


### LYNX-001: Verify the complete native-plugin Web fallback chain

- Scope: Lynx SDK, generated fallback entry and server assets; parent baseline `4df1e97b3a7874d08d1d74ce799baa9295b512b4`.
- Evidence (2026-11-15): media plugin native/Web builds passed while the real Chromium 121 fallback remained blank due to the injected plugin base, relative Worker URLs, a missing bridge module and srcdoc initialization under COEP. An isolated comparison without fallback COEP loaded the bundle and real plugin APIs. See the plugin's `VERIFICATION.md`.
- Rule / Done right: install the bridge before loading an absolute bundle URL; serve its module through shared assets, retain deployment prefixes and revalidate unversioned bridge files. Verify native frames and HTML fallback separately through rendering, GET/POST and persistence. Ordinary WebView plugins retain COEP; document the Lynx fallback exception and isolated cross-origin embedding limitation.
- Seen 1× (2026-11-15). Status: working-tree fixes, not committed or published. Flutter devices and authenticated third-party import/download remain unverified.

### DOWNLOAD-001: Auto-download must match formats against the latest song record after backfill

- Scope: JS plugin `songs.setAutoDownload`, cache-completion auto-download and `internal/services.GetOrTranscode`, `feat/auto-download-convert-rules` baseline `3829f98`.
- Evidence (2026-12-02, real ffmpeg + SQLite): the cache-completion callback backfilled `song.Format=mov`, but `TryAutoDownload` still matched the pre-backfill snapshot, so source-id-only songs were saved as `.mov`. When the transcode queue consumed the 60s callback deadline, the original file was copied but the DB update timed out and the song stayed `remote`. `NormalizeFormat` treated `mp4` and `m4a` as the same format, so an mp4 with a video track was saved unchanged.
- Rule / fix: match `convert_rules` in `Download` after reloading the latest song; give transcoding and persistence independent budgets detached from the callback deadline; probe real video streams with ffprobe and force audio-only m4a; remove the written file when the DB update fails.
- Done right: `song_downloader_test.go` covers first backfill, transcode timeout, plugins omitting `convert_rules`, and mp4→m4a audio-only output with real ffmpeg/ffprobe and `:memory:` SQLite. The backfill and mp4 cases produced `.mov` / `.mp4` on the old implementation and pass with the fix.
- Follow-up on #605 and #606 that day showed that an active refresh can skip backfill. Use the acquired cache extension when the source format is still missing. The native probe must report frame count and frame rates to distinguish continuous MJPEG from artwork. Check the saved extension, audio tracks and database video flag for explicit M4A downloads. Claim concurrent downloads’ destination names exclusively before cleaning up a failed write.
- Seen 1× (2026-12-02).

### Long-lived HTTP responses must flush immediately and be sealed before the handler returns

- Evidence (2026-12-25): the first version of plugin streaming responses (`req.createStream()`) only called `WriteHeader` without flushing, so clients never saw response headers; flushing right after `respond()` fixed it. Without sealing, `GOWORK=off go test -race -count=5 -run TestResponseStreamHEADHasNoBody ./internal/jsplugin/` reproduced bridge goroutines racing `net/http`'s `finishRequest` over a writer already returned to the `sync.Pool`.
- Rule / fix: flush immediately after writing headers; seal the response under lock before the handler returns and never append an error response once headers are sent; route every quota release through one atomic take so concurrent close/finish cannot double-decrement.
- Done right: `api_bridge_response_stream_test.go` covers late writes rejected after sealing and 200 iterations of `end()` racing a client disconnect with the quota staying at 0; integration tests cover no appended error body when the handler throws and `onClose` on client disconnect.
- Once headers are sent Go stops the background read, so a failed write is the only way to notice a disconnected client; disconnect tests must keep writing until the send buffer fills (small writes only land in the kernel buffer).
- Seen 1× (2026-12-25).

### Test explicit remote formats on both first play and cache hits

- Reproduced [songloft-org/songloft#657](https://github.com/songloft-org/songloft/issues/657) on `7a58a96`. The first MP3 request returned all 480,044 bytes of the WAV source. Cache-hit tests alone missed the proxy path.
- Start with an empty cache, shut down the upstream server, replay the same request and compare the original-quality bytes. In `TestColdRemoteMP3BeforeUpstreamEOF`, the server withholds the last 4096 bytes until the first MP3 write, demonstrating that encoding starts during download. `TestColdRemoteMP3Range` checks output offsets beyond the source file length.
- Also cover a source already in the requested format. With an empty format field, the first request re-encoded a 60-second MP3 to 2,400,000 bytes. The cached response had only 960,932 bytes, invalidating resume offsets. After the fix, `TestColdRemoteMP3Passthrough` verifies identical bytes on first play, replay and range reads. `TestColdRemoteMislabeledMP3Head` checks HEAD and GET for a mislabeled MP3.
- Seen 1× (2026-12-27).
