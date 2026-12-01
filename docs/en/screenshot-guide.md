# Screenshot Update Guide

The documentation homepage, the [full screenshot gallery](./screenshots.md), and both language versions of the README share the Lynx Web images in `docs/public/screenshots/`.

## Prepare a demo server

1. Build the full Songloft server with embedded Lynx Web from the main repository. The frontend build uses the checked-out `clients/player-lynx` revision.

   ```bash
   make build-frontend-web-embedded
   make build-prod
   ./songloft -port 58191 -db /path/to/demo.db -music /path/to/demo-music
   ```

2. Scan music with cover art into a dedicated demo server and keep a few regular playlists with covers. Choose a playlist for the detail and player shots. Its first track should play and have cover art and synced lyrics. Set **Settings → Appearance → Theme** to **Follow system**.
3. Run `npm ci` in `docs/`. Install Google Chrome and FFmpeg with `libwebp` support. The Chrome environment needs Simplified Chinese fonts.

## Capture screenshots

Run from `docs/`:

```bash
SL_URL=http://127.0.0.1:58191 SL_PLAYLIST=潮汐回声 npm run screenshots
```

- `SL_URL` defaults to `http://localhost:58091` and accepts a deployment subpath. The script reads `embedded-build.json` to verify the Lynx Web version and commit served.
- `SL_USER` and `SL_PASS` default to the local demo credentials `admin` / `admin`.
- `SL_PLAYLIST` matches the playlist name. Without it, the script picks the first playlist with a cover from the list.
- `SL_SCREENSHOT_DIR` can point to a preview output directory. The default is `docs/public/screenshots/`.
- `SL_BROWSER_CDP` connects to an existing Chrome instance. You can also launch headless Chrome directly in Docker and let Playwright set each viewport.

  ```bash
  docker run --rm --network host --tmpfs /tmp --entrypoint google-chrome \
    browserless/chrome:latest --headless=new --no-sandbox --disable-dev-shm-usage \
    --remote-debugging-port=9222 --user-data-dir=/tmp/songloft-chrome about:blank
  # In another terminal, run from docs/
  SL_BROWSER_CDP=http://127.0.0.1:9222 SL_URL=http://127.0.0.1:58191 \
    SL_PLAYLIST=潮汐回声 npm run screenshots
  ```

Playwright locates Lynx Web controls and uses the UI to sign in, navigate, and play music. Separate browser contexts provide the light and dark color schemes. The script checks the target screen, cover loading, and playback progress before capture and writes the WebP files after the full set completes.

## Review the images

Home, Library, Playlists, Playlist Detail, Immersive Player, and Settings each have three layouts in light and dark, for 36 images. The filename pattern is `<screen>-<layout>[-dark].webp`.

| Layout | Viewport | Device pixel ratio | Output |
| --- | ---: | ---: | ---: |
| Desktop | 1440 × 900 | 1.5 | 2160 × 1350 |
| Tablet | 820 × 1180 | 1.5 | 1230 × 1770 |
| Phone | 390 × 844 | 2 | 780 × 1688 |

Run `npm run docs:dev` and check the theme and hero image on both homepages, plus the full-size links in the gallery. Check that the library, settings, and player display public demo content. Update the images and the version and commit shown in both galleries together.
