#!/usr/bin/env bash
# 从 favicon.svg 生成项目所需的所有 Web PNG 图标
# 依赖: node (>= 18), 会自动临时安装 sharp
# 用法: ./scripts/generate-icons.sh

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORKDIR=$(mktemp -d)
trap 'rm -rf "$WORKDIR"' EXIT

echo "Installing sharp in temp dir..."
cd "$WORKDIR"
npm init -y --silent >/dev/null 2>&1
npm install sharp --silent 2>&1 | tail -1

# 把脚本写到临时目录（这样 import sharp 能按 node_modules 就近解析）
cat > "$WORKDIR/gen.mjs" <<SCRIPT
import { readFileSync, writeFileSync, mkdirSync } from 'fs';
import { resolve } from 'path';
import sharp from 'sharp';

const root = '${ROOT}';
const buildDir = resolve(root, 'clients/player-build/web-embedded');

const svgBuffer = readFileSync(resolve(root, "docs/public/favicon.svg"));

async function renderPng(size) {
  return sharp(svgBuffer, { density: Math.round(72 * size / 512) * 4 })
    .resize(size, size)
    .png()
    .toBuffer();
}

function ensureDir(path) {
  mkdirSync(path, { recursive: true });
}

const webTasks = [
  { size: 64,  out: resolve(buildDir, 'favicon.png') },
  { size: 192, out: resolve(buildDir, 'icons/Icon-192.png') },
  { size: 512, out: resolve(buildDir, 'icons/Icon-512.png') },
  { size: 192, out: resolve(buildDir, 'icons/Icon-maskable-192.png') },
  { size: 512, out: resolve(buildDir, 'icons/Icon-maskable-512.png') },
];


console.log('Generating icons from favicon.svg...\\n');

for (const { size, out } of webTasks) {
  ensureDir(out.substring(0, out.lastIndexOf('/')));
  writeFileSync(out, await renderPng(size));
  console.log('  ✓ ' + size + 'x' + size + ' → ' + out.replace(root + '/', ''));
}

console.log('\\nDone!');
SCRIPT

node "$WORKDIR/gen.mjs"
