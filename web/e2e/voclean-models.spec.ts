// «Локальные аудиомодели» under «Очищенные озвучки» (Обработка): the real
// server without the helper says why there is no switch; its states (the
// switch, the download, a failure, the files left after switching off) fit a
// phone and a desktop.
import type { Page } from '@playwright/test'
import { expect, setupAdmin, test } from './vault'

test.use({ library: 'empty' })

const NAME = 'Локальные аудиомодели'
const MB = 1 << 20

const models = (patch: object) => ({ on: false, state: 'absent', done: 0, total: 150 * MB, stored: 0, ...patch })

/** /api/admin/voclean answering with the models in state m; the switch posts turn it on, downloading. */
async function mockModels(page: Page, m: () => object, set: (next: object) => void) {
  const view = () => ({ done: 12, queued: 3, failed: 0, notEligible: 2, backfill: false, models: m() })
  await page.route('**/api/admin/voclean', (r) => r.fulfill({ json: view() }))
  await page.route('**/api/admin/voclean/models', (r) => {
    set(r.request().method() === 'DELETE' ? models({}) : models({ on: (r.request().postDataJSON() as { on: boolean }).on, state: 'downloading', done: 60 * MB, stored: 60 * MB }))
    return r.fulfill({ json: view() })
  })
}

const noSideways = async (page: Page) =>
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0)

test('a server without the helper offers no switch and says why', async ({ page }) => {
  await setupAdmin(page.request)
  await page.goto('/manage/settings/processing/cleaning')
  await expect(page.getByText(NAME, { exact: true })).toBeVisible()
  await expect(page.getByText(/нет программы для моделей/)).toBeVisible()
  await expect(page.getByRole('switch', { name: NAME })).toHaveCount(0)
})

for (const width of [320, 375, 1440]) {
  test(`the switch and the download at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    await setupAdmin(page.request)
    let state: object = models({})
    await mockModels(page, () => state, (next) => (state = next))
    await page.goto('/manage/settings/processing/cleaning')
    const sw = page.getByRole('switch', { name: NAME })
    await expect(sw).toHaveAttribute('aria-checked', 'false')
    await noSideways(page)
    await sw.click()
    await expect(page.getByRole('progressbar', { name: 'Загрузка моделей' })).toBeVisible()
    await noSideways(page)
    state = models({ on: true, state: 'failed', error: 'audioml: bandit_v2_speech.onnx: the server answered 503 Service Unavailable' })
    await expect(page.getByRole('button', { name: 'Повторить' })).toBeVisible({ timeout: 15_000 })
    await noSideways(page)
    state = models({ state: 'ready', done: 150 * MB, stored: 150 * MB })
    await expect(page.getByRole('button', { name: /Удалить файлы моделей/ })).toBeVisible({ timeout: 15_000 })
    await noSideways(page)
  })
}
