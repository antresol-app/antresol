// What a phone and a narrow tablet once cut, squeezed or pushed out of line,
// measured in a real browser with made-up answers over an empty library:
// - the main capsules of a page keep their whole words, down to 320 pt;
// - «Управление → Файлы»: a row's title has room at every width;
// - badges stand clear of the line above them and of the buttons below;
// - a page's header buttons and a row's field start and end where the rest does;
// - a finger's targets are 44 pt though the control looks smaller, and a pill
//   that takes its line's whole width still starts and ends where the line does;
// - the ▾ of «Смотреть ▾» keeps its chevron centred beside the tighter main part;
// - a book's facts are read, not guessed: 4.5:1 on the page;
// - the home skeleton is as tall as the hero it stands for.
import type { Page } from '@playwright/test'
import { homeFixture } from './fixtures/home'
import { mockLibrary } from './helpers'
import { expect, setupAdmin, test } from './vault'

test.use({ library: 'empty', viewport: { width: 375, height: 812 }, hasTouch: true, isMobile: true })

const card = (kind: string, title: string) => ({
  id: 5, kind, title, subtitle: 'Автор', poster: '', backdrop: '', logo: '', progress: 0, onServer: true, badges: ['SD'],
})
const song = (i: number) => ({
  id: i, title: `Трек ${i}`, artist: 'Артист', artistId: 5, albumId: 5, album: 'Альбом', discNo: 1, trackNo: i, durationMs: 200_000,
  fileId: i, lossless: true, hasLyrics: false, cover: '', starred: false, idx: i,
})
const book = (kind: string) => ({
  card: card(kind, 'Название'), kind, authors: ['Автор'], narrator: '', series: null, description: '', year: 2020, lang: 'ru',
  files: [{ id: 31, format: 'EPUB', size: 1000, durationMs: 60_000 }], seriesId: 0, nextId: 0, readFileId: kind === 'book' ? 31 : 0,
  progress: null, want: false, durationMs: kind === 'audiobook' ? 60_000 : 0, chapters: [], volumes: [], direction: '',
})
const item = {
  ...card('movie', 'Название'), overview: '', genres: [], cast: [], seasons: [], files: [{ id: 5, name: 'a.mkv', size: 1 << 30, audio: [], subs: [] }],
  inWatchlist: false, actions: { play: true, toServer: false, toDevice: true, watchNow: false },
}
const playlist = { playlist: { id: 5, name: 'Мой плейлист', trackCount: 2, durationMs: 400_000, cover: '', covers: [], updatedAt: '2026-10-25T10:00:00Z' }, tracks: [song(1), song(2)] }

async function mock(page: Page) {
  await setupAdmin(page.request)
  await mockLibrary(page)
  await page.route(/\/api\/books\/5$/, (r) => r.fulfill({ json: book(page.url().includes('audiobook') ? 'audiobook' : 'book') }))
  await page.route(/\/api\/items\/9(\?|$)/, (r) => r.fulfill({ json: { ...item, id: 9 } }))
  await page.route(/\/api\/music\/playlists\/5$/, (r) => r.fulfill({ json: playlist }))
  await page.route(/\/api\/music\/home(\?|$)/, (r) => r.fulfill({ json: { shelves: [{ id: 'recent', title: 'Недавно добавленные', cards: [card('album', 'Альбом')] }] } }))
  await page.route(/\/api\/stats\/storage$/, (r) =>
    r.fulfill({
      json: {
        items: ['Очень длинное название фильма, которое не входит в строку', 'Дюна'].map((title, i) => ({
          id: i + 1, kind: 'movie', title, poster: '', size: 9e9, files: 1, addedAt: '2024-01-01T00:00:00Z', lastWatched: null, trash: [{ root: 'movies', paths: [title] }],
        })),
      },
    }),
  )
}

/** The words of the page's buttons that an ellipsis cuts. */
const cut = (page: Page) =>
  page.locator('main :is(button, a) span').evaluateAll((all) =>
    all.filter((e) => getComputedStyle(e).textOverflow === 'ellipsis' && !e.closest('li') && e.scrollWidth > e.clientWidth).map((e) => e.textContent),
  )

/** How far a finger may land above and below the middle of an element and still hit it. */
const reach = (page: Page, selector: string) =>
  page.locator(selector).first().evaluate((el) => {
    el.scrollIntoView({ block: 'center' })
    const r = el.getBoundingClientRect()
    const hit = (x: number, y: number) => el.contains(document.elementFromPoint(x, y))
    const [x, y] = [r.left + r.width / 2, r.top + r.height / 2]
    const out = { w: 0, h: 0 }
    for (const d of [-1, 1]) {
      for (let i = 0.5; hit(x + d * i, y); i += 0.5) out.w += 0.5
      for (let i = 0.5; hit(x, y + d * i); i += 0.5) out.h += 0.5
    }
    return out
  })

for (const width of [320, 375, 393]) {
  test(`${width}: the main capsules keep their words`, async ({ page }) => {
    await page.setViewportSize({ width, height: 812 })
    await mock(page)
    for (const [path, name] of [
      ['/', 'Подробнее'],
      ['/music/playlist/5', 'Перемешать'],
      ['/books/5', 'Хочу прочитать'],
      ['/books/audiobook/5', 'Хочу прочитать'],
    ] as const) {
      await page.goto(path)
      await expect(page.locator('main').getByText(name, { exact: true }).first()).toBeVisible()
      expect(await cut(page), path).toEqual([])
    }
  })
}

for (const width of [375, 744, 768, 1440]) {
  test(`${width}: «Файлы» of «Управление» leaves a title its room`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await mock(page)
    await page.goto('/manage/files')
    const rows = page.getByTestId('storage-item')
    await expect(rows).toHaveCount(2)
    // a short title is whole, a long one has the better part of 200 px
    const titles = await rows.evaluateAll((all) =>
      all.map((li) => {
        const a = li.querySelectorAll('a')[1]!
        return { whole: a.scrollWidth <= a.clientWidth, w: a.getBoundingClientRect().width }
      }),
    )
    expect(titles[1]!.whole).toBe(true)
    expect(titles[0]!.w).toBeGreaterThan(190)
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width)
  })
}

test('badges stand clear of the line above and of what follows', async ({ page }) => {
  await mock(page)
  for (const path of ['/item/9', '/books/5', '/books/audiobook/5']) {
    await page.goto(path)
    const gaps = await page.getByText('SD', { exact: true }).first().evaluate((e) => {
      const list = e.closest('ul')!
      const r = list.getBoundingClientRect()
      return [r.top - list.previousElementSibling!.getBoundingClientRect().bottom, list.nextElementSibling!.getBoundingClientRect().top - r.bottom]
    })
    expect(gaps, path).toEqual([10, 24])
  }
})

test('the music header starts at the page’s edge, the Kindle field ends at its row’s', async ({ page }) => {
  await mock(page)
  await page.goto('/music')
  const title = await page.getByRole('heading', { level: 1 }).boundingBox()
  const button = await page.getByRole('button', { name: 'Перемешать все' }).boundingBox()
  expect(button!.x).toBe(title!.x)
  await page.goto('/settings')
  const field = page.getByRole('textbox', { name: 'Адрес Kindle' })
  const insets = await field.evaluate((e) => {
    const box = e.parentElement!.getBoundingClientRect()
    const row = e.closest('[class*="_row_"]')!.getBoundingClientRect()
    return [box.left - row.left, row.right - box.right]
  })
  expect(insets[0]).toBeCloseTo(insets[1]!, 0)
})

test('a finger’s targets are 44 pt', async ({ page }) => {
  await mock(page)
  await page.goto('/calendar')
  await expect(page.getByRole('radio')).toHaveCount(2)
  expect((await reach(page, 'main [role="radio"]')).h).toBeGreaterThanOrEqual(43.5)
  await page.goto('/books/audiobook/5')
  await expect(page.getByRole('button', { name: /^Скорость/ })).toBeVisible()
  expect((await reach(page, 'main button[aria-label^="Скорость"]')).h).toBeGreaterThanOrEqual(43.5)
  await page.goto('/manage/files')
  await expect(page.getByTestId('storage-item')).toHaveCount(2)
  const box = await reach(page, '[data-testid="storage-item"] label')
  expect(Math.min(box.w, box.h)).toBeGreaterThanOrEqual(43.5)
})

/** How far a pill's painted edges stand from its parent's content, left and right (`background-clip` leaves out a finger's extra room). */
const pillInsets = (page: Page, name: string) =>
  page.getByRole('radiogroup', { name, exact: true }).evaluate((e) => {
    const [cs, box, parent] = [getComputedStyle(e), e.getBoundingClientRect(), e.parentElement!.getBoundingClientRect()]
    const pad = (side: string) => (cs.backgroundClip === 'content-box' ? parseFloat(cs.getPropertyValue(`padding-${side}`)) : 0)
    return [box.left + pad('left') - parent.left, parent.right - (box.right - pad('right'))]
  })

test('a small pill as wide as its line starts and ends where the line does', async ({ page }) => {
  await mock(page)
  await page.goto('/manage/channels?new=1')
  for (const name of ['Что показывать', 'Кто видит', 'Порядок']) expect(await pillInsets(page, name), name).toEqual([0, 0])
  const channel = { id: 1, number: 1, name: 'Все фильмы', category: 'Кино', personal: false, auto: true, enabled: true, canEdit: false, favorite: false }
  await page.route(/\/api\/channels(\?|$)/, (r) => r.fulfill({ json: { channels: [channel], lastChannel: 1, canManage: true, canCreate: true } }))
  await page.goto('/tv')
  expect(await pillInsets(page, 'Вид')).toEqual([0, 0])
})

test('«Смотреть ▾»: the main part is tight, the chevron stays in the middle of its segment', async ({ page }) => {
  await mock(page)
  // an addon with a way of its own brings the ▾
  await page.route(/\/api\/me$/, async (r) => {
    const res = await r.fetch()
    await r.fulfill({ response: res, json: { ...(await res.json()), addons: true } })
  })
  await page.route(/\/api\/addons\/web$/, (r) => r.fulfill({ json: [{ id: 'demo', entry: '/api/addons/demo/ui/index.js' }] }))
  await page.route('**/api/addons/demo/ui/index.js', (r) =>
    r.fulfill({ contentType: 'text/javascript', body: "__antresol.register('demo', { itemActions: [{ label: 'Иначе', icon: 'play', watchWay: true, run() {} }] })" }),
  )
  await page.goto('/item/9')
  const more = page.getByRole('button', { name: 'Другие способы просмотра' })
  await expect(more).toBeVisible()
  const padding = (e: Element) => [getComputedStyle(e).paddingLeft, getComputedStyle(e).paddingRight]
  expect(await more.evaluate(padding)).toEqual(['12px', '14px'])
  expect(await page.getByRole('button', { name: 'Смотреть', exact: true }).evaluate(padding)).toEqual(['12px', '12px'])
})

test('the line of facts under a title has the contrast of small text', async ({ page }) => {
  await mock(page)
  for (const [path, text] of [['/books/5', /^EPUB · /], ['/books/audiobook/5', '1 мин']] as const) {
    await page.goto(path)
    // white-ish text with an alpha over the black page: the blend, then WCAG's ratio
    const ratio = await page.getByText(text).first().evaluate((e) => {
      const [r, g, b, a = 1] = getComputedStyle(e).color.match(/[\d.]+/g)!.map(Number) as [number, number, number, number?]
      const lin = [r, g, b].map((c) => ((c * a) / 255 <= 0.03928 ? (c * a) / 255 / 12.92 : (((c * a) / 255 + 0.055) / 1.055) ** 2.4))
      return (0.2126 * lin[0]! + 0.7152 * lin[1]! + 0.0722 * lin[2]! + 0.05) / 0.05
    })
    expect(ratio, path).toBeGreaterThan(4.5)
  }
})

for (const width of [744, 768]) {
  test(`${width}: a profile’s row keeps one «⋯» beside the sidebar`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await mock(page)
    await page.goto('/manage/profiles')
    await expect(page.getByRole('button', { name: /^Действия: / })).toHaveCount(1)
    await expect(page.getByRole('button', { name: 'Изменить' })).toHaveCount(0)
  })
}

for (const height of [667, 812]) {
  test(`375 × ${height}: the home skeleton is as tall as the hero`, async ({ page }) => {
    await page.setViewportSize({ width: 375, height })
    await mock(page)
    let answer!: () => void
    const wait = new Promise<void>((r) => (answer = r))
    await page.route(/\/api\/home(\?|$)/, async (r) => {
      await wait
      await r.fulfill({ json: homeFixture })
    })
    await page.goto('/')
    const skeleton = await page.locator('[class*="_heroSkeleton_"]').boundingBox()
    answer()
    const hero = page.locator('[class*="_hero_"]').first()
    await expect(hero).toBeVisible()
    expect((await hero.boundingBox())!.height).toBe(skeleton!.height)
  })
}
