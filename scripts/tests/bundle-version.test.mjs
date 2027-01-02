import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const workflow = readFileSync(
  new URL("../../.github/workflows/release.yml", import.meta.url),
  "utf8",
);
const job = workflow
  .split("\n  build-bundled-lynx:\n")[1]
  .split("\n  create-release:")[0];

test("Android and iOS embed the same backend release metadata", () => {
  const flags = job.match(
    /MOBILE_BACKEND_LDFLAGS: >-\n((?:        [^\n]+\n)+)/,
  )?.[1];
  assert.ok(flags, "Bundle builds must pass the backend version to gomobile");
  for (const [field, value] of Object.entries({
    Version: "${{ needs.prepare.outputs.version_tag }}",
    GitCommit: "${{ needs.prepare.outputs.backend_sha }}",
    BuildTime: "${{ needs.prepare.outputs.build_time }}",
    BuildType: "lite",
  })) {
    assert.ok(
      flags.includes(`-X songloft/internal/version.${field}=${value}`),
      field,
    );
  }
  const commands = job.replaceAll(/\\\n\s*/g, " ");
  assert.match(
    commands,
    /gomobile bind -target=android[^\n]*-ldflags="\$MOBILE_BACKEND_LDFLAGS"/,
  );
  assert.match(
    commands,
    /build-bundle-ios-backend\.sh [^\n]*"\$MOBILE_BACKEND_LDFLAGS"/,
  );
});
