// «Продолжить» as the TV apps draw it (owner round 12.12): the curated home
// with the new card fields, desktop and phone, dark and light, the «•••»
// menu open. Opt-in; the pictures go to SHOTS_DIR:
//   SHOTS_DIR=/some/dir npx playwright test e2e/screenshots-continue.spec.ts --project visual
import path from 'node:path'
import type { Browser } from '@playwright/test'
import type { Card, Home } from '../src/api/types'
import { homeFixture } from './fixtures/home'
import { mockLibrary } from './helpers'
import { ADMIN, expect, setupAdmin, test } from './vault'

const DIR = process.env.SHOTS_DIR ?? ''
test.skip(!DIR, 'set SHOTS_DIR to take the «Продолжить» screenshots')
test.use({ library: 'empty' })

const shelf = (id: string) => homeFixture.shelves.find((s) => s.id === id)!.cards
const byTitle = (title: string) => [...shelf('recent-series'), ...shelf('recent-movies')].find((c) => c.title === title)!

const episode = (show: Card, id: number, season: number, n: number, progress: number, durationSec: number): Card => ({
  ...show,
  id,
  kind: 'episode',
  title: `Серия ${n}`,
  subtitle: `${show.title} · Сезон ${season}, серия ${n}`,
  seriesId: show.id,
  season,
  episode: n,
  progress,
  durationSec,
})

const home: Home = {
  ...homeFixture,
  shelves: homeFixture.shelves.map((s) =>
    s.id !== 'continue'
      ? s
      : {
          ...s,
          cards: [
            episode(byTitle('Планета Земля II'), 901, 1, 2, 0, 2880),
            // no logo: the title's words over the art, two lines at most
            episode({ ...byTitle('Семь миров, одна планета'), logo: '' }, 902, 1, 4, 0.35, 2820),
            {
              ...byTitle('Как Витька Чеснок вёз Лёху Штыря в дом инвалидов'),
              id: 903,
              durationSec: 7860,
            },
            episode(byTitle('Голубая планета II'), 904, 2, 10, 0.6, 3120),
            {
              ...byTitle('Интерстеллар'),
              id: 905,
              progress: 0.4,
              durationSec: 10140,
            },
          ],
        },
  ),
}

const VIEWPORTS = [
  {
    tag: 'desktop',
    width: 1440,
    height: 900,
    deviceScaleFactor: 2,
    isMobile: false,
  },
  {
    tag: 'phone',
    width: 390,
    height: 844,
    deviceScaleFactor: 3,
    isMobile: true,
  },
] as const

async function shoot(browser: Browser, baseURL: string, v: (typeof VIEWPORTS)[number], scheme: 'dark' | 'light') {
  const ctx = await browser.newContext({
    baseURL,
    viewport: { width: v.width, height: v.height },
    deviceScaleFactor: v.deviceScaleFactor,
    isMobile: v.isMobile,
    hasTouch: v.isMobile,
    colorScheme: scheme,
    locale: 'ru-RU',
    reducedMotion: 'reduce',
  })
  const page = await ctx.newPage()
  await mockLibrary(page, home)
  expect(
    (
      await page.request.post('/api/login', {
        data: { userId: 1, password: ADMIN.password },
      })
    ).ok(),
  ).toBeTruthy()
  await page.goto('/')
  const region = page.getByRole('region', { name: 'Продолжить' })
  await expect(region).toBeVisible()
  await region.evaluate((el) => el.scrollIntoView({ block: 'center' }))
  await page.waitForLoadState('networkidle')
  await page.waitForTimeout(600)
  const name = (what: string) => path.join(DIR, `web-${v.tag}-${scheme}-${what}.png`)
  await page.screenshot({ path: name('continue') })
  await region
    .getByRole('button', { name: /^Действия: / })
    .first()
    .click()
  await expect(page.getByRole('menuitem', { name: 'Перейти к сериалу' })).toBeVisible()
  await page.waitForTimeout(400)
  await page.screenshot({ path: name('continue-menu') })
  await ctx.close()
}

test('«Продолжить» cards', async ({ browser, vaultURL }) => {
  test.setTimeout(180_000)
  const first = await browser.newContext({ baseURL: vaultURL })
  await setupAdmin(first.request)
  await first.close()
  for (const v of VIEWPORTS) {
    for (const scheme of ['dark', 'light'] as const) await shoot(browser, vaultURL, v, scheme)
  }
})
