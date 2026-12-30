// The book reader under a finger: a phone with a fractional pixel ratio, real
// touch events. On such a screen a page offset is never exactly the scroll
// position, which is what made a tap's page turn slide straight back.
// Dragging needs raw touch events, which only Chromium gives a test.
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Page } from '@playwright/test'
import { BOOKS, linkedEpub } from './books-media'
import { expect, scanLibrary, setupAdmin, test } from './vault'

test.use({ library: 'books', viewport: { width: 412, height: 915 }, deviceScaleFactor: 2.625, hasTouch: true, isMobile: true })

/** Where the paginator stands: its scroll offset and the width (or height) of one page. */
function place(page: Page) {
  return page.evaluate(() => {
    const paginator = document.querySelector('foliate-view')!.shadowRoot!.querySelector('foliate-paginator')!
    const box = paginator.shadowRoot!.getElementById('container')!
    const { width } = box.getBoundingClientRect()
    return { left: box.scrollLeft, top: box.scrollTop, width }
  })
}

/** The page on screen, once the book has stopped moving; fails between two pages. */
async function settledPage(page: Page): Promise<number> {
  await page.waitForTimeout(900) // a turn or a slide back takes 300 ms
  const { left, width } = await place(page)
  const n = Math.round(left / width)
  expect(Math.abs(left - n * width), `offset ${left} is between pages of ${width}`).toBeLessThan(1)
  return n
}

async function openBook(page: Page) {
  // foliate keeps its parts in closed shadow roots; the test reads the scroll position inside
  await page.addInitScript(() => {
    const attach = Element.prototype.attachShadow
    Element.prototype.attachShadow = function (init) {
      return attach.call(this, { ...init, mode: 'open' })
    }
    // a phone may run a tap's click, and the page turn it starts, before the next frame: every time here,
    // where headless Chromium on its own happens to draw the frame first
    const frame = window.requestAnimationFrame.bind(window)
    window.requestAnimationFrame = (run) => window.setTimeout(() => frame(run), 30)
  })
  await setupAdmin(page.request)
  await scanLibrary(page.request, (s) => s.books >= 3)
  await page.goto('/books')
  await page.getByRole('link', { name: new RegExp(BOOKS.epub) }).first().click()
  await page.getByRole('link', { name: 'Читать' }).click()
  await expect(page.getByTestId('reader')).toHaveAttribute('data-ready', 'true', { timeout: 15_000 })
  await expect.poll(async () => (await place(page)).left).toBeGreaterThan(0)
}

type Point = [x: number, y: number]

/** A finger from `from` to `to` in `steps` moves, `ms` apart. */
async function drag(page: Page, from: Point, to: Point, steps: number, ms: number) {
  const cdp = await page.context().newCDPSession(page)
  const at = (i: number) => [{ x: from[0] + ((to[0] - from[0]) * i) / steps, y: from[1] + ((to[1] - from[1]) * i) / steps }]
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: at(0) })
  for (let i = 1; i <= steps; i++) {
    if (ms) await page.waitForTimeout(ms)
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: at(i) })
  }
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
  await cdp.detach()
}

test('a tap on the side of a page turns it and it stays turned', async ({ page }) => {
  await openBook(page)
  const first = await settledPage(page)
  for (const turned of [1, 2, 3]) {
    await page.touchscreen.tap(380, 450)
    expect(await settledPage(page)).toBe(first + turned)
  }
  await page.touchscreen.tap(30, 450)
  expect(await settledPage(page)).toBe(first + 2)
})

test('a tap on a link to a later page of another chapter lands there', async ({ page }) => {
  const images = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'images')
  const book = linkedEpub(path.join(images, 'garlic-poster.jpg'))
  await page.route('**/api/stream/**', (r) => r.fulfill({ status: 200, contentType: 'application/epub+zip', body: book }))
  await openBook(page)
  await settledPage(page)
  const frame = page.frames().find((f) => f !== page.mainFrame())!
  const at = await frame.evaluate(() => {
    const a = document.querySelector('a[href]')!.getBoundingClientRect()
    const f = window.frameElement!.getBoundingClientRect()
    return { x: f.left + a.left + a.width / 2, y: f.top + a.top + a.height / 2 }
  })
  await page.touchscreen.tap(at.x, at.y)
  await expect.poll(() => page.getByTestId('reader').getAttribute('data-locator')).toMatch(/^epubcfi\(\/6\/4!/)
  // not the chapter's first page, where the old offset would put it
  expect(await settledPage(page)).toBeGreaterThan(1)
})

test('a swipe turns the page and a short slow drag slides back', async ({ page, browserName }) => {
  test.skip(browserName !== 'chromium', 'raw touch events need Chromium')
  await openBook(page)
  const first = await settledPage(page)
  await drag(page, [340, 450], [140, 452], 5, 16)
  expect(await settledPage(page)).toBe(first + 1)
  await drag(page, [100, 450], [300, 452], 5, 16)
  expect(await settledPage(page)).toBe(first)
  // the page follows the finger, then returns
  const { left } = await place(page)
  await drag(page, [250, 450], [190, 450], 6, 120)
  expect(await settledPage(page)).toBe(first)
  expect((await place(page)).left).toBeCloseTo(left, 0)
})

test('a flick right after a tap turns once more', async ({ page, browserName }) => {
  test.skip(browserName !== 'chromium', 'raw touch events need Chromium')
  // without the slide a turn lands at once and then holds the paginator for a moment
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await openBook(page)
  const first = await settledPage(page)
  await page.touchscreen.tap(380, 450)
  await drag(page, [250, 450], [190, 450], 2, 0)
  expect(await settledPage(page)).toBe(first + 2)
})

test('in scroll mode a drag scrolls and the text stays where it was left', async ({ page, browserName }) => {
  test.skip(browserName !== 'chromium', 'raw touch events need Chromium')
  await openBook(page)
  await page.evaluate(() => {
    document.querySelector('foliate-view')!.shadowRoot!.querySelector('foliate-paginator')!.setAttribute('flow', 'scrolled')
  })
  await page.waitForTimeout(900)
  const before = (await place(page)).top
  await drag(page, [206, 600], [206, 300], 10, 30)
  await page.waitForTimeout(900)
  const after = (await place(page)).top
  expect(after).toBeGreaterThan(before + 100)
  await page.waitForTimeout(900)
  expect((await place(page)).top).toBeCloseTo(after, 0)
})
