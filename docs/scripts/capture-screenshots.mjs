// Capture the embedded Lynx Web UI through its normal login and navigation.
import { execFile } from 'node:child_process'
import { mkdir, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'

const base = new URL(process.env.SL_URL ?? 'http://localhost:58091')
base.pathname = base.pathname.replace(/\/?$/, '/')
const out = process.env.SL_SCREENSHOT_DIR
  ? resolve(process.env.SL_SCREENSHOT_DIR)
  : fileURLToPath(new URL('../public/screenshots/', import.meta.url))

const viewports = [
  { name: 'desktop', viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1.5 },
  { name: 'tablet', viewport: { width: 820, height: 1180 }, deviceScaleFactor: 1.5 },
  { name: 'mobile', viewport: { width: 390, height: 844 }, deviceScaleFactor: 2 },
]

function encodeWebP(png) {
  return new Promise((resolve, reject) => {
    const encoder = execFile('ffmpeg', [
      '-hide_banner', '-loglevel', 'error', '-f', 'image2pipe', '-c:v', 'png', '-i', 'pipe:0',
      '-frames:v', '1', '-c:v', 'libwebp', '-lossless', '1', '-compression_level', '6',
      // Output the encoded image directly so FFmpeg can write a complete RIFF header to stdout.
      '-f', 'image2pipe', 'pipe:1',
    ], { encoding: 'buffer', maxBuffer: 8 * 1024 * 1024 }, (error, webp) => {
      if (error) reject(error)
      else resolve(webp)
    })
    encoder.stdin.on('error', reject)
    encoder.stdin.end(png)
  })
}

async function signIn(page) {
  await page.goto(base.href)
  await page.locator('lynx-view .login__input input[type="text"]').fill(process.env.SL_USER ?? 'admin')
  await page.locator('lynx-view .login__input input[type="password"]').fill(process.env.SL_PASS ?? 'admin')
  await page.getByTestId('agreement-checkbox').click()
  await page.getByTestId('login-button').click()
  await page.getByTestId('home-greeting').waitFor()
}

async function waitForCover(page, selector) {
  await page.locator(selector).first().waitFor()
  await page.waitForFunction((selector) => {
    const root = document.querySelector('lynx-view')?.shadowRoot
    const images = [...(root?.querySelectorAll(selector) ?? [])]
    const visible = images.filter((image) => {
      const rect = image.getBoundingClientRect()
      return rect.width > 0 && rect.height > 0 && rect.bottom > 0 && rect.top < innerHeight
        && rect.right > 0 && rect.left < innerWidth
    })
    return visible.length > 0 && visible.every((image) => {
      const img = image.shadowRoot?.querySelector('img')
      return img?.complete && img.naturalWidth > 0
    })
  }, selector)
}

async function capture(page, name, theme, screenshots) {
  const shot = async (scene) => {
    await page.locator(`.theme-root.theme-${theme}.platform-web`).waitFor()
    const file = `${scene}-${name}${theme === 'dark' ? '-dark' : ''}.webp`
    screenshots.set(file, await page.screenshot({ animations: 'disabled' }))
    console.log(file)
  }

  await signIn(page)
  await page.locator(`[data-testid="shell-root"][data-breakpoint="${name}"]`).waitFor()
  await page.waitForFunction(() => {
    const root = document.querySelector('lynx-view')?.shadowRoot
    const home = root?.querySelector('.home')
    const stats = home?.querySelector('.home-stats__headline-value')
    if (!(Number(stats?.textContent) > 0)) return false
    const hasTwoSections = home.querySelectorAll('.home-section').length > 1
    const usesColumns = hasTwoSections && home.getBoundingClientRect().width >= 900
    return home.classList.contains('home--bento') === usesColumns
  })
  await waitForCover(page, 'x-image.playlist-card__cover')
  await shot('home')

  await page.getByTestId('nav-item-settings').click()
  await page.getByTestId('settings-root').waitFor()
  await shot('settings')

  await page.getByTestId('nav-item-library').click()
  await waitForCover(page, 'x-image.song-row__cover')
  await shot('library')

  await page.getByTestId('library-view-row-playlist_normal')
    .or(page.getByTestId('library-view-pill-playlist_normal')).filter({ visible: true }).click()
  const cards = page.locator('.playlists .playlist-card').filter({
    has: page.locator('x-image.playlist-card__cover'),
    hasText: process.env.SL_PLAYLIST,
  })
  await cards.first().waitFor()
  await waitForCover(page, '.playlists x-image.playlist-card__cover')
  await shot('playlists')

  await cards.first().locator('.playlist-card__name').click()
  const play = page.getByTestId('playlist-toolbar-play-all')
  await play.waitFor()
  await waitForCover(page, 'x-image.playlist-detail__cover')
  await page.locator('.song-row__title').first().waitFor()
  await shot('playlist-detail')

  await play.click()
  await page.locator('.mini-player__title').waitFor()
  await page.waitForFunction(() => {
    const fill = document.querySelector('lynx-view')?.shadowRoot?.querySelector('.mini-player__progress-fill')
    return parseFloat(fill?.style.width) > 0
  })
  await page.locator('.mini-player__meta').click()
  await waitForCover(page, 'x-image.full-player__cover-img')
  if (name !== 'mobile') await page.locator('.player-lyrics__inner').waitFor()
  await shot('player')
}

const metadataResponse = await fetch(new URL('embedded-build.json', base))
const metadata = metadataResponse.ok && await metadataResponse.json()
if (metadata?.frontend !== 'lynx' || !metadata.client?.git_commit) {
  throw new Error('SL_URL must serve a Songloft build with embedded Lynx Web.')
}
console.log(`Lynx Web ${metadata.client.version} (${metadata.client.git_commit})`)

const browser = process.env.SL_BROWSER_CDP
  ? await chromium.connectOverCDP(process.env.SL_BROWSER_CDP)
  : await chromium.launch({ channel: 'chrome' })
const screenshots = new Map()
try {
  for (const colorScheme of ['light', 'dark']) {
    for (const { name, viewport, deviceScaleFactor } of viewports) {
      const context = await browser.newContext({
        viewport, deviceScaleFactor, colorScheme, locale: 'zh-CN', reducedMotion: 'reduce',
      })
      try {
        const page = await context.newPage()
        page.setDefaultTimeout(15_000)
        await capture(page, name, colorScheme, screenshots)
      } catch (cause) {
        throw new Error(`Capture failed for ${name} / ${colorScheme}.`, { cause })
      } finally {
        await context.close()
      }
    }
  }
} finally {
  await browser.close()
}

// Encode the complete set before writing the release assets.
for (const [file, png] of screenshots) {
  screenshots.set(file, await encodeWebP(png))
}
await mkdir(out, { recursive: true })
for (const [file, bytes] of screenshots) {
  await writeFile(resolve(out, file), bytes)
}
console.log(`Wrote ${screenshots.size} screenshots to ${out}`)
