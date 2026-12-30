// The book reader under a finger: a phone with a fractional pixel ratio, real
// touch events. On such a screen a page offset is never exactly the scroll
// position, which is what made a tap's page turn slide straight back.
// Dragging needs raw touch events, which only Chromium gives a test.
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Page } from '@playwright/test'
import { BOOKS, variantEpub, type Variant } from './books-media'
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

/** `lateFrame`: the next frame comes after a tap's click, not before it. */
async function openBook(page: Page, { lateFrame = true } = {}) {
  // foliate keeps its parts in closed shadow roots; the test reads the scroll position inside
  await page.addInitScript((late) => {
    const attach = Element.prototype.attachShadow
    Element.prototype.attachShadow = function (init) {
      return attach.call(this, { ...init, mode: 'open' })
    }
    // a phone may run a tap's click, and the page turn it starts, before the next frame: every time here,
    // where headless Chromium on its own happens to draw the frame first
    const frame = window.requestAnimationFrame.bind(window)
    if (late) window.requestAnimationFrame = (run) => window.setTimeout(() => frame(run), 30)
  }, lateFrame)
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

const IMAGES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'images')

/** Serves the reader this variant of the test book. */
async function serve(page: Page, variant: Variant) {
  const book = variantEpub(path.join(IMAGES, 'garlic-poster.jpg'), variant)
  await page.route('**/api/stream/**', (r) => r.fulfill({ status: 200, contentType: 'application/epub+zip', body: book }))
}

const locator = (page: Page) => page.getByTestId('reader').getAttribute('data-locator')

/** Taps the element of the section on screen that `selector` names (the middle of it). */
async function tapInBook(page: Page, selector: string) {
  for (const f of page.frames()) {
    if (f === page.mainFrame()) continue
    const at = await f
      .evaluate((sel) => {
        const el = document.querySelector(sel)
        if (!el) return null
        const r = el.getBoundingClientRect()
        const frame = window.frameElement!.getBoundingClientRect()
        return { x: frame.left + r.left + r.width / 2, y: frame.top + r.top + r.height / 2 }
      }, selector)
      .catch(() => null)
    if (at) return page.touchscreen.tap(at.x, at.y)
  }
  throw new Error(`no ${selector} in the book`)
}

/** Turns on until the reader is at `where`: a tap on the right side, or `turn`. */
async function turnTo(page: Page, where: RegExp, turn = () => page.touchscreen.tap(380, 450)) {
  for (let i = 0; i < 30 && !where.test((await locator(page)) ?? ''); i++) {
    await turn()
    await page.waitForTimeout(600)
  }
  expect(await locator(page)).toMatch(where)
}

const chapter2 = /^epubcfi\(\/6\/4!/
/** A place a few pages into the second chapter, for the links to point at. */
const FAR = '<p id="far">Здесь.</p>\n'
const linked = (link: string): Variant => ({ marks: { 0: { 0: link }, 1: { 15: FAR } } })

for (const [kind, link, selector] of [
  ['a link', '<p><a href="ch2.xhtml#far">Дальше</a></p>\n', 'a'],
  ['an SVG link', '<p><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="200" height="40"><a xlink:href="ch2.xhtml#far"><text x="0" y="30">Дальше</text></a></svg></p>\n', 'svg text'],
  ['an image map', '<p><img src="cover.jpg" alt="" usemap="#m" width="120" height="120"/><map name="m"><area shape="rect" coords="0,0,120,120" href="ch2.xhtml#far" alt="Дальше"/></map></p>\n', 'img'],
] as const) {
  test(`a tap on ${kind} to a later page of another chapter lands there`, async ({ page }) => {
    await serve(page, linked(link))
    // the click may come first or the frame may: here the section loads while the frame is drawn
    await openBook(page, { lateFrame: false })
    await settledPage(page)
    await tapInBook(page, selector)
    await expect.poll(() => locator(page)).toMatch(chapter2)
    // not the chapter's first page, where the old offset would put it
    const there = await settledPage(page)
    expect(there).toBeGreaterThan(1)
    // and the reader still answers a finger
    await page.touchscreen.tap(380, 450)
    expect(await settledPage(page)).toBe(there + 1)
  })
}

test('a tap on an SVG link to the web opens it and leaves the page as it was', async ({ page }) => {
  await page.addInitScript(() => {
    window.open = (url) => {
      ;((window.top as unknown as { opened?: string[] }).opened ??= []).push(String(url))
      return null
    }
  })
  await serve(page, linked('<p><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="200" height="40"><a xlink:href="https://example.org/x"><text x="0" y="30">Сайт</text></a></svg></p>\n'))
  await openBook(page)
  const first = await settledPage(page)
  await tapInBook(page, 'svg text')
  await expect.poll(() => page.evaluate(() => (window as unknown as { opened?: string[] }).opened)).toEqual(['https://example.org/x'])
  expect(await settledPage(page)).toBe(first)
  await page.touchscreen.tap(380, 450)
  expect(await settledPage(page)).toBe(first + 1)
})

test('a book that begins with an SVG page is read past it and past the next one', async ({ page }) => {
  await serve(page, { picturesBefore: [0, 1] })
  await openBook(page)
  // the drawing is on the screen, whole: it is three times the size of the phone
  const drawn = () =>
    Promise.all(
      page.frames().map((f) =>
        f
          .evaluate(() => {
            if (document.documentElement.localName !== 'svg') return false
            const r = document.querySelector('text')!.getBoundingClientRect()
            const frame = window.frameElement!.getBoundingClientRect()
            return r.width > 0 && frame.left + r.left >= 0 && frame.left + r.right <= window.top!.innerWidth
          })
          .catch(() => false),
      ),
    ).then((all) => all.includes(true))
  await expect.poll(drawn).toBe(true)
  await turnTo(page, /^epubcfi\(\/6\/4!/) // the first chapter
  await turnTo(page, /^epubcfi\(\/6\/6!/) // the drawing between
  await turnTo(page, /^epubcfi\(\/6\/8!/) // the second chapter
  await page.touchscreen.tap(206, 450) // the panels
  await page.getByRole('button', { name: 'Поиск' }).click()
  const sheet = page.getByRole('dialog', { name: 'Поиск по книге' })
  await sheet.getByRole('searchbox').fill('колокольня')
  await sheet.getByRole('button', { name: 'Найти' }).click()
  await expect(sheet.getByText(/^Найдено \d+ совпадени/)).toBeVisible({ timeout: 15_000 })
})

for (const [by, key] of [
  ['taps', undefined],
  ['the keys', 'ArrowRight'],
] as const) {
  test(`a section that cannot be shown is turned past by ${by}`, async ({ page }) => {
    // the second chapter fails while it is being laid out
    await page.addInitScript((title) => {
      const select = Range.prototype.selectNodeContents
      Range.prototype.selectNodeContents = function (node) {
        if ((node as Element).localName === 'body' && node.textContent?.includes(title)) throw new Error('cannot lay out')
        select.call(this, node)
      }
    }, BOOKS.chapters[1]!)
    await openBook(page)
    await turnTo(page, /^epubcfi\(\/6\/6/, key ? () => page.keyboard.press(key) : undefined)
  })
}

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
