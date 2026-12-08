# Songloft Scripts Directory

This directory contains automation scripts for the Songloft backend, covering version management, build helpers, submodule syncing, and more. Multi-platform binary builds, Docker image packaging, and GitHub Release creation are all handled by [`.github/workflows/release.yml`](../.github/workflows/release.yml).

## 📋 Script List

| Script | Purpose |
|--------|---------|
| `build-embedded-web.mjs` | Builds full-edition Lynx Web, separates parent/client identities, applies engine patches and precompresses assets |
| `release-all.sh` | One-command release: Flutter client → Lynx client → commit submodule pointers → parent backend (the same argument set is forwarded to all three bump scripts) |
| `bump-version.sh` | Bumps `VERSION` in `Makefile` and the Swagger `@version` in `main.go`, then commits + tags + atomically pushes (once the tag is pushed, the release workflow takes over). Shares the **unified release contract** with both client repos' bump scripts |
| `submodule-update.sh` | Batch-syncs all git submodules to the latest main |
| `submodule-push.sh` | Batch-pushes all submodules that have unpushed commits to their remote |
| `docker-entrypoint.sh` | Startup entrypoint inside the Docker image (not invoked directly) |
| `plugin-build.sh` | Builds a single JS plugin, outputting a `.jsplugin.zip` |
| `plugin-release.sh` | Uploads a `.jsplugin.zip` to the corresponding GitHub Release |
| `generate-icons.sh` | Generates all PNG/ICO icons from `favicon.svg` (requires Node.js 18+) |
| `fetch-issues.mjs` / `sync-docs.mjs` | Documentation sync helpers |
| `test_tag.sh` | Manual smoke-test script for the `pkg/tag` command-line tools |
| `ai-review-context.mjs` | Read-only parent/recursive-submodule inventory, open Issues, commits, and worktree fingerprints; writes partial reports and exits 1 for gaps |

## AI Development Evidence

Requires Node.js 22+, Git, and authenticated `gh` for Issues. Run from the parent repository and save reports under the task's `$RUN_TMP` directory. The script refuses to overwrite existing files.

```bash
node scripts/ai-review-context.mjs inventory --output "$RUN_TMP/songloft-inventory.json"
node scripts/ai-review-context.mjs issues --output "$RUN_TMP/songloft-issues.json"
node scripts/ai-review-context.mjs commits --since 2026-10-12T00:00:00+08:00 --until 2026-10-13T00:00:00+08:00 --output "$RUN_TMP/songloft-review.json"
node --test scripts/tests/ai-review-context.test.mjs
```

Issues are fully paginated, exclude PRs, retain assignees, and deduplicate repositories. Uninitialized modules still have Issues queried, but unknown nested manifests produce gaps. `complete=false` / exit 1 means incomplete coverage, not an empty backlog. Commits use local history without establishing remote freshness. Collection does not assess fixes, update lessons, or schedule an AI. See the [AI workflow](../docs/en/ai-development.md).

## 🚀 Release Workflow

### Unified release contract

The parent `scripts/bump-version.sh`, `clients/player-flutter/scripts/bump-version.sh`, and `clients/player-lynx/scripts/bump-version.sh` share identical parameters and behavior:

```bash
./scripts/bump-version.sh [major|minor|patch|release|X.Y.Z[-prerelease]] [--dry-run] [--yes] [--no-push]
```

- Preflight runs before any write: on `main`, clean worktree, new version strictly newer, `v<new>` tag absent locally and remotely, local main contains `origin/main`; any failure exits immediately.
- `--dry-run` prints the plan only (no writes, no network); `--yes` skips the interactive confirmation; `--no-push` keeps the commit/tag local.
- commit → annotated tag → `git push --atomic` of main and that tag in one shot. **Published tags are never overwritten**; on failure the state is kept, with no automatic rollback.
- The last stdout line prints `v<version>` (logs go to stderr) so the output chains cleanly.

### One-command release (all three repos)

```bash
./scripts/release-all.sh patch            # Flutter → Lynx → gitlink commit → parent
./scripts/release-all.sh 2.14.0 --dry-run # preview every plan with zero writes
```

Ordering constraint: each client script commits + tags + pushes (triggering its own CI) → the parent records both gitlinks in a dedicated commit (pathspec-limited, never sweeping unrelated changes) → the parent bump script (which requires a clean tree, hence the gitlink commit must land first) pushes the backend tag. Stops on first failure; no rollback.

Version plans and confirmation prompts appear immediately on stderr. Cancelling any repository's confirmation (including pressing Enter) stops the entire sequence instead of skipping that repository; completed steps remain in place. A child script that does not return a valid `v<version>` also stops the sequence.

### Parent-only release

```bash
# Bump locally + create tag + push
./scripts/bump-version.sh patch        # x.y.z → x.y.(z+1)
# or: make bump TYPE=patch
```

Once the tag is pushed, [`release.yml`](../.github/workflows/release.yml) automatically:

1. Builds lite + full editions of the binaries for 7 platforms (Linux amd64/arm64/armv7, macOS amd64/arm64, Windows amd64/arm64)
2. Builds and pushes multi-architecture Docker images (linux/amd64, linux/arm64, linux/arm/v7) to Docker Hub
3. Generates sha256 checksums
4. Creates a GitHub Release and uploads all artifacts
5. Uses [`requarks/changelog-action`](https://github.com/requarks/changelog-action) to generate a changelog from Conventional Commits, uses it as the Release Notes, and prepends the content to the top of `CHANGELOG.md`, committing it back to `main`

### Self-hosted standby for Windows Bundle

For development builds from `main`, Release can start a GitHub-hosted Windows build first. The external dispatcher runs `node scripts/windows-bundle-dispatch.mjs dispatch-backup` every 30 seconds. After the Windows job has queued for three minutes without a runner assignment, the dispatcher starts a standby build if the matching runner is online and idle. Both attempts use the source and FFmpeg request from the same Release run.

- Create an organization runner group named `songloft-release`. Grant access only to `songloft-org/songloft` and `songloft-org/songloft/.github/workflows/windows-bundle.yml@refs/heads/main`. Run the Windows service with a dedicated work directory, an unprivileged account, and the `songloft-release-win-x64` label.
- The dispatcher uses the local `gh` login to check the runner group and start standby builds. Keep that login on the dispatcher host. The build service uses the read-only workflow token.
- Set the repository variable `SONGLOFT_WINDOWS_DISPATCHER_ACTOR_ID` to the numeric GitHub ID of the dispatcher account. From that account, run `gh workflow run windows-bundle.yml --ref main -f execution=smoke` to build on the self-hosted runner and upload a test package to Actions. After validating the package, set `SONGLOFT_WINDOWS_RUNNER_FALLBACK` to `true`. Set it to `false` to return new Release runs to direct GitHub-hosted Windows builds.
- Release checks the artifact SHA-256 and ZIP contents, then accepts the first verified build. The standby build can be canceled independently of Release and its other build jobs. Release tags use the existing GitHub-hosted Windows build path.

## 🔁 submodule-update.sh

Batch-syncs all submodules (`clients/player-flutter` / `plugins/toolchain` / `pkg/tag` / `plugins/src/*` / `jsplugins`, etc.) to their respective main branches:

```bash
./scripts/submodule-update.sh
```

## 🔌 JS Plugin Build Scripts

| Script | Purpose |
|------|------|
| `plugin-build.sh <plugin-name>` | Enters `plugins/src/<plugin-name>/`, runs `pnpm install && pnpm run build`, and copies the artifacts into `jsplugins/` |
| `plugin-release.sh <plugin-name>` | Uploads the corresponding `.jsplugin.zip` to the GitHub Release of that plugin's submodule |

See `plugins/toolchain/README.md` for the detailed plugin development workflow.

## 🧪 test_tag.sh

A manual smoke test for the `cmd/tag`, `cmd/sum`, and `cmd/check` command-line tools provided by `pkg/tag`. Run `go install ./pkg/tag/cmd/...` before executing it.

## 📍 Repository Notes

- **Code & release repository**: https://github.com/songloft-org/songloft
- **Docker image**: [songloft/songloft](https://hub.docker.com/r/songloft/songloft) (keeps the original namespace)
