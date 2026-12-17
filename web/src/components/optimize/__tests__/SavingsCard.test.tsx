// «Сжатие сэкономило …»: the card over the optimizer's savings. One disk and
// two, a saving more than the disk has room for, the empty state, and what is
// still pending; the card that asks the server for its numbers.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import type { OptimizeDiskSavings, OptimizeSavings } from '../../../api/optimize'
import { setLanguagePref } from '../../../i18n'
import { SavingsCard, SavingsView } from '../SavingsCard'

const GB = 2 ** 30
const TB = 2 ** 40

const disk = (patch: Partial<OptimizeDiskSavings> = {}): OptimizeDiskSavings => ({ roots: ['/media/movies'], total: 4 * TB, used: 2.84 * TB, free: 1.16 * TB, saved: 412 * GB, ...patch })
const savings = (patch: Partial<OptimizeSavings> = {}): OptimizeSavings => ({
  disks: [disk()],
  saved: 412 * GB,
  pending: 20 * GB,
  // far ahead: the clock never makes the day «скоро»
  pendingDate: '2099-12-08T12:00:00Z',
  pendingLastDate: '2099-12-08T12:00:00Z',
  files: 128,
  savedLast30Days: 96 * GB,
  ...patch,
})

/** The widths the bar's segments are drawn at, in percent of the disk. */
const widths = (bar: HTMLElement): number[] => Array.from(bar.children, (s) => parseFloat((s as HTMLElement).style.width))

afterEach(() => vi.unstubAllGlobals())

describe('SavingsView', () => {
  it('one disk: the headline, a bar over the whole disk, the legend and the facts', () => {
    render(<SavingsView savings={savings()} />)
    expect(screen.getByRole('heading', { name: 'Сжатие сэкономило 412 ГБ' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Диск 4,0 ТБ' })).toBeInTheDocument()
    // used, then saved; the rest of the track is free too: the saving is part of the free space
    const bar = screen.getByRole('img', { name: 'Диск 4,0 ТБ: занято 2,8 ТБ, свободно 1,2 ТБ, из них 412 ГБ благодаря сжатию' })
    const [used = 0, saved = 0] = widths(bar)
    expect(used).toBeCloseTo(71, 5)
    expect(saved).toBeCloseTo((412 / 4096) * 100, 5)
    expect(bar.children).toHaveLength(2)
    // the legend says the disk's real free space (4 − 2,84 = 1,16 ТБ), and how much of it compression gave back
    const [usedItem, freeItem] = within(screen.getByRole('list')).getAllByRole('listitem')
    expect(usedItem).toHaveTextContent(/^Занято 2,8 ТБ$/)
    expect(freeItem).toHaveTextContent(/^Свободно 1,2 ТБ, из них 412 ГБ — благодаря сжатию$/)
    // blue is used, green is the saving; the free dot is the track's
    expect(usedItem!.querySelector<HTMLElement>('[style]')!.style.background).toBe('var(--blue)')
    expect(freeItem!.querySelectorAll('span')).toHaveLength(2)
    expect(freeItem!.querySelector<HTMLElement>('[style]')!.style.background).toBe('var(--green)')
    expect(screen.getByText('Без сжатия диск был бы заполнен на 81 % вместо 71 %')).toBeInTheDocument()
    expect(screen.getByText('+ 20,0 ГБ освободится 8 декабря')).toBeInTheDocument()
    expect(screen.getByText('128 файлов сжато · за 30 дней 96,0 ГБ')).toBeInTheDocument()
    // with one disk there is nothing to tell it from: no folders
    expect(screen.queryByText('/media/movies')).toBeNull()
  })

  it('the bar and the dots are drawn with palette tokens only', () => {
    const { container } = render(<SavingsView savings={savings()} />)
    const colours = [...container.querySelectorAll<HTMLElement>('[style*="background"]')].map((e) => e.style.background)
    expect(colours).toHaveLength(4) // two segments, two dots
    for (const c of colours) expect(c).toMatch(/^var\(--[a-z-]+\)$/)
    expect(new Set(colours)).toEqual(new Set(['var(--blue)', 'var(--green)']))
  })

  it('two disks: a bar for each, with its own folders and its own numbers', () => {
    render(
      <SavingsView
        savings={savings({
          disks: [disk({ roots: ['/a/movies', '/a/series'], total: 1000 * GB, used: 600 * GB, saved: 160 * GB }), disk({ roots: ['/b/movies'], total: 2000 * GB, used: 100 * GB, saved: 0 })],
          saved: 160 * GB,
        })}
      />,
    )
    const blocks = screen.getAllByTestId('optimize-savings-disk')
    expect(blocks).toHaveLength(2)
    expect(within(blocks[0]!).getByRole('heading', { name: 'Диск 1000 ГБ' })).toBeInTheDocument()
    expect(within(blocks[0]!).getByText('/a/movies, /a/series')).toBeInTheDocument()
    expect(within(blocks[0]!).getByText('Без сжатия диск был бы заполнен на 76 % вместо 60 %')).toBeInTheDocument()
    expect(within(blocks[1]!).getByText('/b/movies')).toBeInTheDocument()
    // nothing saved on the second disk: no saved segment, no legend entry, no comparison
    const bar = within(blocks[1]!).getByRole('img')
    expect(bar.children).toHaveLength(1)
    expect(widths(bar)[0]).toBeCloseTo(5, 5)
    expect(within(blocks[1]!).queryByText(/благодаря сжатию/)).toBeNull()
    expect(within(blocks[1]!).getByText('Свободно 1,9 ТБ')).toBeInTheDocument()
    expect(within(blocks[1]!).queryByText(/Без сжатия/)).toBeNull()
    // the first disk's free space is the disk's own: 1000 − 600 = 400, 160 of it from compression
    expect(within(blocks[0]!).getByText('Свободно 400 ГБ, из них 160 ГБ — благодаря сжатию')).toBeInTheDocument()
    // the headline is the total of the card, not of one disk
    expect(screen.getByRole('heading', { name: 'Сжатие сэкономило 160 ГБ' })).toBeInTheDocument()
  })

  it('a saving more than the disk has room for is cut to the room and says so', () => {
    render(<SavingsView savings={savings({ disks: [disk({ total: 100 * GB, used: 90 * GB, free: 10 * GB, saved: 30 * GB })], saved: 30 * GB })} />)
    // the headline keeps the true number; the bar fills the disk and no more
    expect(screen.getByRole('heading', { name: 'Сжатие сэкономило 30,0 ГБ' })).toBeInTheDocument()
    const bar = screen.getByRole('img')
    const [used = 0, saved = 0] = widths(bar)
    expect(used + saved).toBeCloseTo(100, 5)
    expect(saved).toBeCloseTo(10, 5)
    expect(screen.getByText(/Без сжатия данные не поместились бы на диск/)).toBeInTheDocument()
    expect(screen.queryByText(/Без сжатия диск был бы заполнен/)).toBeNull()
    // all of the 10 GB that are free are thanks to compression: the bar has nothing left over
    expect(screen.getByText('Свободно 10,0 ГБ, из них 10,0 ГБ — благодаря сжатию')).toBeInTheDocument()
  })

  it('before the first compression finishes: a short empty state, no zeros, no bar', () => {
    const { container } = render(<SavingsView savings={savings({ files: 0, saved: 0, pending: 0, pendingDate: null, savedLast30Days: 0 })} />)
    expect(screen.getByRole('heading', { name: 'Пока ничего не сжато' })).toBeInTheDocument()
    expect(screen.getByText(/Когда сожмётся первый файл/)).toBeInTheDocument()
    expect(screen.queryByRole('img')).toBeNull()
    expect(container).not.toHaveTextContent(/\d/)
  })

  it('pending: the line is there only while some originals are kept', () => {
    const { rerender } = render(<SavingsView savings={savings()} />)
    expect(screen.getByText(/освободится 8 декабря/)).toBeInTheDocument()
    rerender(<SavingsView savings={savings({ pending: 0, pendingDate: null })} />)
    expect(screen.queryByText(/освободится/)).toBeNull()
  })

  it('«вместо 71 %» stays on one line: a number keeps its % and its «вместо» with no-break spaces', () => {
    render(<SavingsView savings={savings()} />)
    const note = screen.getByText(/Без сжатия диск был бы/)
    expect(note.textContent).toBe('Без сжатия диск был бы заполнен на\u00a081\u00a0% вместо\u00a071\u00a0%')
  })

  it('purges on one day: «освободится 8 декабря», even when they are hours apart', () => {
    render(<SavingsView savings={savings({ pendingDate: '2099-12-08T11:00:00Z', pendingLastDate: '2099-12-08T12:00:00Z' })} />)
    expect(screen.getByText('+ 20,0 ГБ освободится 8 декабря')).toBeInTheDocument()
  })

  it('purges on several days: «освободится до 12 декабря», the last one’s day', () => {
    render(<SavingsView savings={savings({ pendingDate: '2099-12-08T12:00:00Z', pendingLastDate: '2099-12-12T12:00:00Z' })} />)
    expect(screen.getByText('+ 20,0 ГБ освободится до 12 декабря')).toBeInTheDocument()
    expect(screen.queryByText(/8 декабря/)).toBeNull()
  })

  it('a day that is past reads «скоро»: the purge has not come round yet', () => {
    const { rerender } = render(<SavingsView savings={savings({ pendingDate: '2020-12-08T12:00:00Z', pendingLastDate: '2020-12-08T12:00:00Z' })} />)
    expect(screen.getByText('+ 20,0 ГБ освободится скоро')).toBeInTheDocument()
    // the first is past and the last is not: all of it is freed by the last day
    rerender(<SavingsView savings={savings({ pendingDate: '2020-12-08T12:00:00Z', pendingLastDate: '2099-12-12T12:00:00Z' })} />)
    expect(screen.getByText('+ 20,0 ГБ освободится до 12 декабря')).toBeInTheDocument()
    // no last day: the first one's
    rerender(<SavingsView savings={savings({ pendingDate: '2020-12-08T12:00:00Z', pendingLastDate: null })} />)
    expect(screen.getByText('+ 20,0 ГБ освободится скоро')).toBeInTheDocument()
  })

  it('an answer without the last day is read as one day', () => {
    render(<SavingsView savings={savings({ pendingLastDate: null })} />)
    expect(screen.getByText('+ 20,0 ГБ освободится 8 декабря')).toBeInTheDocument()
  })

  it('everything compressed so far is still kept: nothing is freed yet, and what comes is said', () => {
    render(<SavingsView savings={savings({ disks: [disk({ saved: 0 })], saved: 0, files: 3, savedLast30Days: 0 })} />)
    expect(screen.getByRole('heading', { name: 'Пока ничего не освобождено' })).toBeInTheDocument()
    expect(screen.getByText('+ 20,0 ГБ освободится 8 декабря')).toBeInTheDocument()
    expect(screen.getByText('3 файла сжато')).toBeInTheDocument()
    expect(screen.queryByText(/благодаря сжатию/)).toBeNull()
    expect(screen.getByText('Свободно 1,2 ТБ')).toBeInTheDocument()
  })

  it('«Медиатека»: one bar as long as the library was before compression — now, freed, still to be freed — with both ends at its head', () => {
    // 1,8 ТБ now; 412 ГБ freed and 20 ГБ to come: 2,2 ТБ before; the kept originals 50 ГБ beside the files
    const library = { bytes: 1.8 * TB, kept: 50 * GB, before: 1.8 * TB + 432 * GB }
    render(<SavingsView savings={savings({ library })} />)
    const meter = screen.getByTestId('optimize-library')
    expect(within(meter).getByRole('heading', { name: 'Медиатека' })).toBeInTheDocument()
    expect(within(meter).getByText('было 2,2 ТБ → станет 1,8 ТБ')).toBeInTheDocument()
    const bar = within(meter).getByRole('img')
    const w = widths(bar)
    expect(w).toHaveLength(3)
    expect(w[0]! + w[1]! + w[2]!).toBeCloseTo(100, 5)
    expect(w[1]! / w[2]!).toBeCloseTo(412 / 20, 5)
    expect(within(meter).getByText('Освобождено')).toBeInTheDocument()
    expect(within(meter).getByText('Освободится')).toBeInTheDocument()
    expect(within(meter).queryByText('Свободно')).toBeNull()
    expect(within(meter).getByText('Сейчас на диске 1,8 ТБ: вместе с сохранёнными оригиналами (50,0 ГБ)')).toBeInTheDocument()
    // the colours are the palette's
    for (const seg of Array.from(bar.children) as HTMLElement[]) expect(seg.style.background).toMatch(/var\(--(blue|green)\)/)
  })

  it('«Медиатека» with every original gone: «стало», no paler part, no line about originals; none from an older server', () => {
    const { unmount } = render(<SavingsView savings={savings({ pending: 0, pendingDate: null, pendingLastDate: null, library: { bytes: TB, kept: 0, before: TB + 412 * GB } })} />)
    const meter = screen.getByTestId('optimize-library')
    expect(within(meter).getByText('было 1,4 ТБ → стало 1,0 ТБ')).toBeInTheDocument()
    expect(widths(within(meter).getByRole('img'))).toHaveLength(2)
    expect(within(meter).queryByText(/оригиналами/)).toBeNull()
    unmount()
    render(<SavingsView savings={savings()} />)
    expect(screen.queryByTestId('optimize-library')).toBeNull()
  })

  it('a server whose disks are not shown still has its headline and facts', () => {
    render(<SavingsView savings={savings({ disks: [] })} />)
    expect(screen.getByRole('heading', { name: 'Сжатие сэкономило 412 ГБ' })).toBeInTheDocument()
    expect(screen.queryByRole('img')).toBeNull()
    expect(screen.getByText(/128 файлов сжато/)).toBeInTheDocument()
  })

  it.each([
    [1, '1 файл сжат'],
    [2, '2 файла сжато'],
    [5, '5 файлов сжато'],
    [11, '11 файлов сжато'],
    [21, '21 файл сжат'],
    [22, '22 файла сжато'],
  ])('Russian plural of the files: %i', (n, text) => {
    render(<SavingsView savings={savings({ files: n, savedLast30Days: 0 })} />)
    expect(screen.getByText(text)).toBeInTheDocument()
  })

  it('in English', () => {
    setLanguagePref('en')
    try {
      render(<SavingsView savings={savings({ files: 1 })} />)
      expect(screen.getByRole('heading', { name: 'Compression has saved 412 GB' })).toBeInTheDocument()
      expect(screen.getByRole('heading', { name: 'Disk 4.0 TB' })).toBeInTheDocument()
      expect(screen.getByText('Without compression the disk would be 81% full instead of 71%')).toBeInTheDocument()
      expect(screen.getByText('+ 20.0 GB frees up on December 8')).toBeInTheDocument()
      expect(screen.getByText('Free 1.2 TB, 412 GB of it thanks to compression')).toBeInTheDocument()
      expect(screen.getByText('Used 2.8 TB')).toBeInTheDocument()
      expect(screen.getByText('1 file compressed · 96.0 GB in the last 30 days')).toBeInTheDocument()
    } finally {
      setLanguagePref('ru') // the suite hands the next test Russian again
    }
  })
})

describe('SavingsCard', () => {
  const answer = (body: unknown, status = 200) => vi.fn(async (_url?: RequestInfo | URL) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }))

  it('asks the server for the numbers and draws them', async () => {
    const fetch = answer(savings())
    vi.stubGlobal('fetch', fetch)
    render(<SavingsCard />)
    expect(await screen.findByRole('heading', { name: 'Сжатие сэкономило 412 ГБ' })).toBeInTheDocument()
    expect(String(fetch.mock.calls[0]?.[0])).toBe('/api/admin/optimize/savings')
  })

  it('holds the card’s place with a placeholder while the numbers are on their way', () => {
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(() => undefined)))
    const { container } = render(<SavingsCard />)
    const holder = screen.getByTestId('optimize-savings-loading')
    expect(holder).toHaveAttribute('aria-busy', 'true')
    expect(holder.querySelectorAll('[aria-hidden]').length).toBeGreaterThanOrEqual(5)
    expect(container).not.toHaveTextContent(/\d/)
    expect(screen.queryByTestId('optimize-savings')).toBeNull()
  })

  it('the placeholder gives way to the card, and to the message when there are no numbers', async () => {
    vi.stubGlobal('fetch', answer(savings()))
    const { unmount } = render(<SavingsCard />)
    expect(await screen.findByTestId('optimize-savings')).toBeInTheDocument()
    expect(screen.queryByTestId('optimize-savings-loading')).toBeNull()
    unmount()
    vi.stubGlobal('fetch', answer({ error: 'x' }, 500))
    render(<SavingsCard />)
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.queryByTestId('optimize-savings-loading')).toBeNull()
  })

  it('reads the numbers again when the refresh key changes, and keeps the card while it does', async () => {
    let answerNow = savings()
    const fetch = vi.fn(async (_url?: RequestInfo | URL) => new Response(JSON.stringify(answerNow), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    vi.stubGlobal('fetch', fetch)
    const { rerender } = render(<SavingsCard refreshKey={0} />)
    expect(await screen.findByRole('heading', { name: 'Сжатие сэкономило 412 ГБ' })).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledTimes(1)
    answerNow = savings({ saved: 500 * GB })
    rerender(<SavingsCard refreshKey={1} />)
    expect(await screen.findByRole('heading', { name: 'Сжатие сэкономило 500 ГБ' })).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledTimes(2)
    // the same key is not a reason to ask again
    rerender(<SavingsCard refreshKey={1} />)
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('says it could not, and does not draw an answer that is not the savings', async () => {
    vi.stubGlobal('fetch', answer({}))
    render(<SavingsCard />)
    expect(await screen.findByText('Не удалось узнать, сколько места сэкономило сжатие')).toBeInTheDocument()
    expect(screen.queryByTestId('optimize-savings')).toBeNull()
  })

  it('a failure of the server is said the same way', async () => {
    vi.stubGlobal('fetch', answer({ error: 'x' }, 500))
    render(<SavingsCard />)
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Не удалось узнать'))
  })
})

describe('SavingsChart', () => {
  /** 30 days up to 2026-12-17, nothing saved but on the days given (index: GB saved, GB kept). */
  const days = (some: Record<number, [number, number]>) =>
    Array.from({ length: 30 }, (_, i) => {
      const d = new Date(2026, 10, 18 + i)
      const day = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
      const [saved = 0, kept = 0] = some[i] ?? []
      return { day, saved: saved * GB, kept: kept * GB }
    })

  it('a bar per day, scaled to the busiest one, its figure at the top; the first day and «Сегодня» under the ends', () => {
    render(<SavingsView savings={savings({ days: days({ 0: [4, 0], 10: [8, 0], 28: [2, 0], 29: [3, 3] }) })} />)
    const chart = screen.getByTestId('optimize-savings-chart')
    const plot = within(chart).getByRole('img', { name: 'Сэкономлено по дням за 30 дней: всего 20,0 ГБ, больше всего 8,0 ГБ (28 нояб.)' })
    const bars = plot.querySelectorAll('li')
    expect(bars).toHaveLength(30)
    const heights = (i: number) => Array.from(bars[i]!.querySelectorAll<HTMLElement>('span'), (s) => parseFloat(s.style.height))
    expect(heights(10)).toEqual([100])
    expect(heights(0)).toEqual([50])
    expect(heights(5)).toEqual([])
    // today: the kept part on top, paler, over the freed one
    const today = bars[29]!.querySelectorAll<HTMLElement>('span')
    expect(Array.from(today, (s) => parseFloat(s.style.height))).toEqual([37.5, 37.5])
    expect(today[0]!.className).toMatch(/barKept/)
    expect(within(chart).getByText('8,0 ГБ')).toBeInTheDocument()
    expect(within(chart).getByText('18 нояб.')).toBeInTheDocument()
    expect(within(chart).getByText('Сегодня')).toBeInTheDocument()
    // a kept part: the legend says the two greens
    expect(within(chart).getByText('Освобождено')).toBeInTheDocument()
    expect(within(chart).getByText('Освободится')).toBeInTheDocument()
    // its place: under the headline, over the disk
    const disk = screen.getByTestId('optimize-savings-disk')
    expect(chart.compareDocumentPosition(disk) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('no legend when everything is freed; no chart when nothing finished in the 30 days, nor from an older server', () => {
    const { unmount } = render(<SavingsView savings={savings({ days: days({ 3: [1, 0] }) })} />)
    expect(screen.getByTestId('optimize-savings-chart')).toBeInTheDocument()
    expect(screen.queryByText('Освободится')).toBeNull()
    unmount()
    const again = render(<SavingsView savings={savings({ days: days({}) })} />)
    expect(screen.queryByTestId('optimize-savings-chart')).toBeNull()
    again.unmount()
    render(<SavingsView savings={savings()} />)
    expect(screen.queryByTestId('optimize-savings-chart')).toBeNull()
  })
})
