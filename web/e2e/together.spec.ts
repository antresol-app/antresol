// «Смотреть вместе» against bin/vault and a real voice service: Александр asks Мама from the title page, Мама sees
// the banner in her own browser and joins from it, the film starts for both, and Александр's pause pauses hers
// within a second. Two browser contexts with a fake microphone; the voice service is `livekit-server` on a port
// of its own, given the key and secret the server itself made (they come in the administrator's config block).
// Skipped, with the reason, where livekit-server is not installed (brew install livekit) or the browser is not
// Chromium (WebKit has no fake microphone).
import { spawn, spawnSync, type ChildProcess } from 'node:child_process'
import type { Page } from '@playwright/test'
import { PLAYBACK } from './media'
import { expect, setupAdmin, test } from './vault'

const hasVoiceService = spawnSync('livekit-server', ['--version'], { stdio: 'ignore' }).status === 0

// One port block per run: the voice service's own address, its TCP and its UDP port
const RTC_PORT = 46_000 + Math.floor(Math.random() * 1_500) * 3

test.skip(!hasVoiceService, 'livekit-server is not installed (brew install livekit): there is no voice service to join')
test.use({
  library: 'playback',
  env: { VAULT_TOGETHER_RTC_URL: `http://127.0.0.1:${RTC_PORT}` },
  launchOptions: { args: ['--disable-audio-output', '--use-fake-ui-for-media-stream', '--use-fake-device-for-media-stream'] },
})
test.describe.configure({ timeout: 120_000 })

const video = (page: Page) => page.getByTestId('player').locator('video')
const paused = (page: Page) => video(page).evaluate((v: HTMLVideoElement) => v.paused)
const currentTime = (page: Page) => video(page).evaluate((v: HTMLVideoElement) => v.currentTime)

/** Starts livekit-server with the key and secret of the Antresol server; resolves once it answers. */
async function startVoiceService(key: string, secret: string) {
  let out = ''
  const proc: ChildProcess = spawn(
    'livekit-server',
    [
      '--config-body',
      [
        `port: ${RTC_PORT}`,
        'bind_addresses: ["127.0.0.1"]',
        'rtc:',
        `  tcp_port: ${RTC_PORT + 1}`,
        `  udp_port: ${RTC_PORT + 2}`,
        '  use_external_ip: false',
        '  node_ip: 127.0.0.1',
        'keys:',
        `  ${JSON.stringify(key)}: ${JSON.stringify(secret)}`,
        'logging:',
        '  level: warn',
      ].join('\n'),
    ],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )
  proc.stdout?.on('data', (b) => (out += String(b)))
  proc.stderr?.on('data', (b) => (out += String(b)))
  const until = Date.now() + 15_000
  for (;;) {
    if (proc.exitCode !== null) throw new Error(`livekit-server exited (${proc.exitCode}):\n${out}`)
    try {
      if ((await fetch(`http://127.0.0.1:${RTC_PORT}/`)).ok) break
    } catch {
      /* not up yet */
    }
    if (Date.now() > until) throw new Error(`livekit-server did not start:\n${out}`)
    await new Promise((r) => setTimeout(r, 100))
  }
  return async () => {
    // not SIGTERM: it drains the rooms and waits for whoever is still in one
    proc.kill('SIGKILL')
    await new Promise((r) => (proc.exitCode !== null || proc.signalCode !== null ? r(null) : proc.once('exit', r)))
  }
}

test('asks from the title page, the other joins from the banner, a pause reaches her within a second', async ({ page, browser, browserName, vaultURL }) => {
  test.skip(browserName !== 'chromium', 'WebKit has no fake microphone to join the voice room with')
  await setupAdmin(page.request)
  await expect
    .poll(async () => ((await (await page.request.get('/api/items?kind=movie')).json()) as { total: number }).total, { timeout: 20_000 })
    .toBeGreaterThanOrEqual(3)
  const movies = (await (await page.request.get('/api/items?kind=movie&limit=50')).json()) as { items: { id: number; title: string }[] }
  const movie = movies.items.find((m) => m.title === PLAYBACK.direct.title)!.id
  const made = await page.request.post('/api/users', { data: { name: 'Мама', avatar: 'grad-3' } })
  expect(made.status(), await made.text()).toBe(201)
  const mom = ((await made.json()) as { id: number }).id

  // the voice service takes the key and secret the server made
  const cfg = (await (await page.request.get('/api/me/together/config')).json()) as { available: boolean; admin: { block: string } }
  expect(cfg.available).toBe(false)
  const pair = /^\s+"([^"]+)": "([^"]+)"\s*$/m.exec(cfg.admin.block)
  expect(pair, 'the key and secret in the administrator\'s block').toBeTruthy()
  const stopVoice = await startVoiceService(pair![1]!, pair![2]!)
  const contexts = [page.context()]
  try {
    // the server notices it within its probe interval (half a minute at most; the first ask is at once)
    await expect.poll(async () => ((await (await page.request.get('/api/me/together/config')).json()) as { available: boolean }).available, { timeout: 40_000 }).toBe(true)

    // Мама is on the app (her own device) before she is asked
    const momCtx = await browser.newContext({ baseURL: vaultURL, locale: 'ru-RU', colorScheme: 'dark', serviceWorkers: 'block' })
    contexts.push(momCtx)
    await momCtx.grantPermissions(['microphone'], { origin: vaultURL })
    await page.context().grantPermissions(['microphone'], { origin: vaultURL })
    expect((await momCtx.request.post('/api/login', { data: { userId: mom } })).ok()).toBeTruthy()
    const momPage = await momCtx.newPage()
    await momPage.goto('/')
    await expect(momPage.getByRole('navigation', { name: 'Разделы' })).toBeVisible()

    // Александр: the title page → «Смотреть вместе» → Мама → «Позвать (1)»
    await page.goto(`/item/${movie}`)
    await page.getByRole('button', { name: 'Смотреть вместе' }).click()
    await page.getByRole('button', { name: 'Позвать: Мама' }).click()
    await page.getByRole('button', { name: 'Позвать (1)' }).click()
    await expect(page).toHaveURL(new RegExp(`/watch/${movie}\\?together=\\d+$`))
    await expect(page.getByTestId('together-capsule')).toBeVisible()
    // the film waits for Мама: the card says so, and the player's centre buttons give way to it
    const wait = page.getByTestId('together-wait')
    await expect(wait).toContainText('Ожидаем: Мама')
    await expect(page.getByRole('button', { name: 'Назад на 10 секунд' })).toBeHidden()

    // Мама: the banner, then the player in the same session
    const banner = momPage.getByTestId('together-invite')
    await expect(banner).toContainText(`зовёт смотреть «${PLAYBACK.direct.title}»`)
    await banner.getByRole('button', { name: 'Смотреть' }).click()
    await expect(momPage).toHaveURL(new RegExp(`/watch/${movie}\\?together=\\d+$`))
    await expect(momPage.getByTestId('together-capsule')).toBeVisible()

    // the film starts for both once both are there
    for (const p of [page, momPage]) {
      await expect.poll(() => paused(p), { timeout: 30_000 }).toBe(false)
      await expect.poll(() => currentTime(p), { timeout: 20_000 }).toBeGreaterThan(1)
    }

    // nobody is waited for any more: the card is gone and the centre buttons are back
    await expect(wait).toBeHidden()
    await expect(page.getByRole('button', { name: 'Назад на 10 секунд' })).toBeVisible()

    // Александр pauses: Мама's film stops within a second, and says who did it
    await page.getByRole('button', { name: 'Пауза' }).click()
    await expect.poll(() => paused(momPage), { timeout: 1_000, intervals: [50] }).toBe(true)
    await expect(momPage.getByText('Александр: пауза')).toBeVisible()

    // Александр asks for more from inside the player: Мама is already here, so she is not offered again
    await page.mouse.move(400, 300)
    await page.getByRole('button', { name: 'Смотреть вместе' }).click()
    await expect(page.getByRole('dialog')).toBeVisible()
    await expect(page.getByRole('button', { name: 'Позвать: Мама' })).toHaveCount(0)
    await expect(page.getByText('Все, кого можно позвать, уже здесь')).toBeVisible()
  } finally {
    for (const c of contexts.slice(1)) await c.close()
    await stopVoice()
  }
})
