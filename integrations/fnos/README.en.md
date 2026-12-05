# Native fnOS packages

fnOS 1.2.1200 or later is required. Choose a storage volume and set the Songloft admin username, password, and service port in the install wizard. The default port is `58091`. Choose another port if it is in use. To change these values later, select Songloft in the fnOS app settings. Saving restarts a running service and updates the desktop entry to the configured port. [fnOS port configuration](https://developer.fnnas.com/docs/core-concepts/manifest/#端口)

Grant access to the music folder in the fnOS app settings, then open Songloft from the desktop to sign in and select the folder. After the library is configured, the icon opens the player. To change the folder later, visit `http://<NAS address>:<service port>/fnos/setup`.

When upgrading an older native package, complete the service settings in the upgrade wizard. The app continues to use `$TRIM_PKGVAR` on the original storage volume and retains the database, plugins, artwork, and cache.

## Local build

Run the commands below from the repository root. The build host needs Python 3.12, `curl`, `readelf`, and ImageMagick. Replace `/path/to/work` with your staging directory.

```sh
make build-frontend-web-embedded
make build-cross GOOS=linux GOARCH=amd64 VERSION=2.13.15 OUTPUT=/path/to/work/songloft-linux-amd64
python3 integrations/fnos/build.py --arch amd64 --version 2.13.15 \
  --backend /path/to/work/songloft-linux-amd64 --output /path/to/work
python3 integrations/fnos/smoke.py /path/to/work/songloft-fnos-amd64.fpk
```

For ARM64, replace `amd64` with `arm64` and run the package smoke test on ARM64 Linux. Each package includes static FFmpeg and FFprobe executables for its architecture.

## GitHub releases

- Development builds from `main` or manual dispatch attach two unsigned FPKs to the [dev Release](https://github.com/songloft-org/songloft/releases/tag/dev) and retain them as workflow artifacts. Use them for manual installation on test devices. App Center submissions use signed stable packages.
- Before pushing the first official tag, create a `fnos-release` Environment in the GitHub repository settings. Restrict deployments to `v*` tags and add the fnOS developer PEM secrets `FNOS_FPK_PRIVATE_KEY` and `FNOS_FPK_CERTIFICATE`.
- Official tags build and verify both signed packages. The GitHub Release includes both files and records their hashes in `checksums.txt`. Submit to the fnOS App Center through the developer console.

The certificate must be issued through the fnOS developer platform. Confirm ownership of the `songloft-native` package ID before submission. [fnOS signing guide](https://developer.fnnas.com/docs/quick-started/app-signing/)
