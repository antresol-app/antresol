// /together/<id>: where an invitation's Telegram button lands (docs/mail.md
// «What arrives in Telegram right away»). On a computer it joins in the web
// player, after the sign-in when there is no session; an invitation that no
// longer stands says so. On a phone it first tries the app
// (antresol://together/<id>) and, the page still in front, goes on in the
// browser.
import { expect, setupAdmin, test } from './vault'
import { ADMIN } from './helpers'

const IPHONE = 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1'

test.use({ library: 'sample' })

async function signInAtPicker(page: import('@playwright/test').Page) {
  await page.waitForURL(/\/profiles$/)
  await page.getByRole('button', { name: new RegExp(ADMIN.name) }).click()
  await page.getByLabel('Пароль', { exact: true }).fill(ADMIN.password)
  await page.getByRole('button', { name: 'Войти' }).click()
}

test('the link signs in first, then joins the session in the player', async ({ page }) => {
  await setupAdmin(page.request)
  await page.request.post('/api/logout')
  // the session itself is the server's (Watch Together needs its voice service): its answer stands in
  await page.route('**/api/me/together/5', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ id: 5, item: { id: 1, title: 'Фильм', poster: '' }, host: { id: 2, name: 'Мама', avatar: 'grad-1' }, members: [] }),
    }),
  )
  await page.goto('/together/5')
  await signInAtPicker(page)
  await page.waitForURL(/\/watch\/1\?together=5$/)
})

test('an invitation that no longer stands says so', async ({ page }) => {
  await setupAdmin(page.request)
  await page.goto('/together/999')
  await expect(page.getByRole('heading', { name: 'Приглашение больше не действует' })).toBeVisible()
  await page.getByRole('button', { name: 'Главная' }).click()
  await expect(page).toHaveURL(/\/$/)
})

test('on a phone it tries the app, then goes on in the browser', async ({ browser, vaultURL }) => {
  const ctx = await browser.newContext({ baseURL: vaultURL, userAgent: IPHONE, hasTouch: true, isMobile: false })
  const page = await ctx.newPage()
  await setupAdmin(page.request)
  await page.request.post('/api/logout')
  await page.goto('/together/999')
  await expect(page.getByRole('button', { name: 'Открыть в приложении' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Смотреть в браузере' })).toBeVisible()
  // no app here: the page stays in front, and the browser takes over (the sign-in first)
  await signInAtPicker(page)
  await expect(page.getByRole('heading', { name: 'Приглашение больше не действует' })).toBeVisible()
  await ctx.close()
})
