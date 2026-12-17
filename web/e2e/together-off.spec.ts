// A server that was not given the voice service's address (VAULT_TOGETHER_RTC_URL unset, the default) shows nothing
// of «Смотреть вместе»: no button on a title page or in the player, to the administrator no more than to anybody
// else, and nothing is asked of the voice service. The administrator finds how to turn it on in «Настройки сервера
// → Внешние сервисы». Needs no voice service (together.spec.ts has the one that does).
import { PLAYBACK } from './media'
import { expect, setupAdmin, test } from './vault'

test.use({ library: 'playback', env: { VAULT_TOGETHER_RTC_URL: '' } })

test('no button for the administrator, the setup in the server settings', async ({ page }) => {
  await setupAdmin(page.request)
  await expect
    .poll(async () => ((await (await page.request.get('/api/items?kind=movie')).json()) as { total: number }).total, { timeout: 20_000 })
    .toBeGreaterThanOrEqual(3)
  const movies = (await (await page.request.get('/api/items?kind=movie&limit=50')).json()) as { items: { id: number; title: string }[] }
  const movie = movies.items.find((m) => m.title === PLAYBACK.direct.title)!.id

  // the API says it is not there, and holds no invitations
  const cfg = (await (await page.request.get('/api/me/together/config')).json()) as { available: boolean; admin: { block: string } }
  expect(cfg.available).toBe(false)
  expect(cfg.admin.block).toContain('VAULT_TOGETHER_RTC_URL')
  expect(await (await page.request.get('/api/me/together')).json()).toEqual([])

  // the title page and the player: the answer is in, and there is no button
  const asked = page.waitForResponse((r) => r.url().endsWith('/api/me/together/config'))
  await page.goto(`/item/${movie}`)
  await asked
  await expect(page.getByRole('heading', { name: PLAYBACK.direct.title, level: 1 })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Смотреть вместе' })).toHaveCount(0)
  await page.goto(`/watch/${movie}`)
  await expect(page.getByTestId('player')).toBeVisible()
  await page.mouse.move(400, 300)
  await expect(page.getByRole('button', { name: 'Смотреть вместе' })).toHaveCount(0)

  // the settings say how to turn it on
  await page.goto('/manage/settings/external')
  await expect(page.getByRole('heading', { name: 'Внешние сервисы', level: 2 })).toBeVisible()
  const row = page.getByRole('button', { name: /Голосовой сервис/ })
  await expect(row).toContainText('Не найден')
  await row.click()
  const sheet = page.getByRole('dialog')
  await expect(sheet).toContainText('livekit/livekit-server')
  await expect(sheet).toContainText('VAULT_TOGETHER_RTC_URL')
  await expect(sheet).toContainText('7881')
})
