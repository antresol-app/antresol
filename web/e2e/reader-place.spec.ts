// The reader and a second device, against a real bin/vault: a reader left open
// goes to the place saved elsewhere when it comes back to the front, and a
// stale one does not write over it. And an SVG page of a book in «Ночь».
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Page } from '@playwright/test'
import { BOOKS, variantEpub } from './books-media'
import { COMICS_AUDIO } from './comics-audio-media'
import { expect, scanLibrary, setupAdmin, test } from './vault'

const IMAGES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'images')

interface Place {
  locator: string
  updatedAt: string | null
}
const place = async (page: Page, id: number) => (await (await page.request.get(`/api/progress/${id}`)).json()) as Place
/** Another device saves a place (no condition, as the apps do). */
const elsewhere = async (page: Page, id: number, locator: string) =>
  expect((await page.request.put(`/api/progress/${id}`, { data: { locator, fraction: 0.5 } })).status()).toBe(204)
/** The reader's window comes back to the front. */
const comeBack = (page: Page) => page.evaluate(() => window.dispatchEvent(new Event('focus')))
const DEBOUNCE = 2600

async function openEpub(page: Page): Promise<number> {
  await setupAdmin(page.request)
  await scanLibrary(page.request, (s) => s.books >= 3)
  await page.goto('/books')
  await page.getByRole('link', { name: new RegExp(BOOKS.epub) }).first().click()
  await expect(page).toHaveURL(/\/books\/\d+$/)
  const id = Number(new URL(page.url()).pathname.split('/').pop())
  await page.getByRole('link', { name: 'Читать' }).click()
  await expect(page.getByTestId('reader')).toHaveAttribute('data-ready', 'true', { timeout: 15_000 })
  return id
}

/** Blank pages: the seeded PDF has only one. */
function pdf(pages: number): Buffer {
  const kids = Array.from({ length: pages }, (_, i) => `${i + 3} 0 R`).join(' ')
  const objects = [
    '<< /Type /Catalog /Pages 2 0 R >>',
    `<< /Type /Pages /Count ${pages} /Kids [${kids}] >>`,
    ...Array.from({ length: pages }, () => '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] >>'),
  ]
  let out = '%PDF-1.4\n'
  const at = objects.map((o, i) => {
    const from = out.length
    out += `${i + 1} 0 obj\n${o}\nendobj\n`
    return from
  })
  const xref = out.length
  out += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n${at.map((n) => `${String(n).padStart(10, '0')} 00000 n \n`).join('')}`
  return Buffer.from(`${out}trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`)
}

test.describe('books', () => {
  test.use({ library: 'books' })
  const locator = (page: Page) => page.getByTestId('reader').getAttribute('data-locator')
  async function turn(page: Page, key: 'ArrowRight' | 'ArrowLeft') {
    const before = await locator(page)
    await page.keyboard.press(key)
    await expect.poll(() => locator(page)).not.toBe(before)
    await page.waitForTimeout(400) // foliate ignores keys while a page turns
  }

  test('a reader left open goes to the place saved elsewhere, and does not write over it', async ({ page }) => {
    const id = await openEpub(page)
    await expect.poll(() => locator(page)).toMatch(/^epubcfi\(/)
    for (let i = 0; i < 3; i++) await turn(page, 'ArrowRight')
    const far = (await locator(page))!
    await expect.poll(async () => (await place(page, id)).locator).toBe(far)
    for (let i = 0; i < 3; i++) await turn(page, 'ArrowLeft')
    const near = (await locator(page))!
    await expect.poll(async () => (await place(page, id)).locator).toBe(near)

    // the other device reads on; coming back here goes there, and saves nothing
    await elsewhere(page, id, far)
    const there = await place(page, id)
    await comeBack(page)
    await expect.poll(() => locator(page)).toBe(far)
    await page.waitForTimeout(DEBOUNCE)
    expect(await place(page, id)).toEqual(there)

    // saved elsewhere while this reader stayed in front: its next page is not written over it
    await elsewhere(page, id, near)
    const newer = await place(page, id)
    await turn(page, 'ArrowRight')
    await page.waitForTimeout(DEBOUNCE)
    expect(await place(page, id)).toEqual(newer)
    // …and it did not jump; reading on here saves again
    expect(await locator(page)).not.toBe(near)
    await turn(page, 'ArrowRight')
    const on = (await locator(page))!
    await expect.poll(async () => (await place(page, id)).locator).toBe(on)
  })

  test('a PDF left open goes to the page saved elsewhere', async ({ page }) => {
    await page.route('**/api/stream/**', (r) => r.fulfill({ status: 200, contentType: 'application/pdf', body: pdf(6) }))
    await setupAdmin(page.request)
    await scanLibrary(page.request, (s) => s.books >= 3)
    await page.goto('/books')
    await page.getByRole('link', { name: new RegExp(BOOKS.pdf) }).first().click()
    await expect(page).toHaveURL(/\/books\/\d+$/)
    const id = Number(new URL(page.url()).pathname.split('/').pop())
    await page.getByRole('link', { name: 'Читать' }).click()
    const reader = page.getByTestId('reader')
    await expect(page.getByText('Страница 1 из 6')).toBeAttached({ timeout: 15_000 })

    await elsewhere(page, id, 'page:5')
    const there = await place(page, id)
    await comeBack(page)
    await expect(page.getByText('Страница 5 из 6')).toBeAttached()
    await page.waitForTimeout(DEBOUNCE)
    expect(await place(page, id)).toEqual(there)
    // reading on saves again
    await page.keyboard.press('ArrowRight')
    await expect(reader).toHaveAttribute('data-locator', 'page:6')
    await expect.poll(async () => (await place(page, id)).locator).toBe('page:6')
  })

  test('an SVG page is read on light paper in «Ночь»', async ({ page }, info) => {
    const book = variantEpub(path.join(IMAGES, 'garlic-poster.jpg'), { picturesBefore: [0], bare: true })
    await page.route('**/api/stream/**', (r) => r.fulfill({ status: 200, contentType: 'application/epub+zip', body: book }))
    await openEpub(page)
    const paper = async () => {
      for (const f of page.frames()) {
        if (f === page.mainFrame()) continue
        const bg = await f
          .evaluate(() => (document.documentElement.localName === 'svg' ? getComputedStyle(document.documentElement).backgroundColor : null))
          .catch(() => null)
        if (bg !== null) return bg
      }
      return null
    }
    await expect.poll(paper).toBe('rgba(0, 0, 0, 0)') // «Оригинал»: the page's own white shows through
    await page.getByRole('button', { name: 'Оформление' }).click()
    await page.getByRole('menuitemradio', { name: 'Ночь' }).click()
    await expect.poll(paper).toBe('rgb(209, 209, 214)')
    await page.keyboard.press('Escape')
    await page.waitForTimeout(600)
    await page.screenshot({ path: info.outputPath('svg-night.png') })
  })
})

test.describe('comics', () => {
  test.use({ library: 'books' })

  test('a volume left open goes to the page saved elsewhere, paged and ribbon', async ({ page }) => {
    await setupAdmin(page.request)
    await scanLibrary(page.request, (s) => s.comics >= 2)
    const list = (await (await page.request.get('/api/books?kind=comic')).json()) as { items: { id: number; title: string }[] }
    const series = list.items.find((b) => b.title === COMICS_AUDIO.comic)!
    const { volumes } = (await (await page.request.get(`/api/books/${series.id}`)).json()) as { volumes: { id: number }[] }
    const id = volumes[0]!.id
    const reader = page.getByTestId('comic-reader')
    await page.goto(`/read/${id}`)
    await expect(reader).toHaveAttribute('data-page', '1')

    await elsewhere(page, id, 'page:4')
    let there = await place(page, id)
    await comeBack(page)
    await expect(reader).toHaveAttribute('data-page', '4')
    await page.waitForTimeout(DEBOUNCE)
    expect(await place(page, id)).toEqual(there)

    await page.getByRole('button', { name: 'Вид' }).click()
    await page.getByRole('menuitemradio', { name: /Лента/ }).click()
    await expect(reader).toHaveAttribute('data-view', 'ribbon')
    await page.waitForTimeout(DEBOUNCE)
    // opening the ribbon is not reading on
    expect(await place(page, id)).toEqual(there)
    await elsewhere(page, id, 'page:2')
    there = await place(page, id)
    await comeBack(page)
    await expect(reader).toHaveAttribute('data-page', '2')
    await page.waitForTimeout(DEBOUNCE)
    expect(await place(page, id)).toEqual(there)
  })
})
