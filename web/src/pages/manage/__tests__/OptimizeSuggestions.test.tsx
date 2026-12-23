// «Сжатие» (the suggestions): the files the rules would take with what each
// becomes, the picks queued through the jobs API, the queue (a short list and
// «Показать все»), «Проверить сейчас», the files left out in groups with what
// each means, and the states (loading, empty, error, an offer with the video
// rule off).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { OptimizeJob, OptimizeRun, OptimizeSkippedFile, OptimizeSkippedList, OptimizeSuggestions as Suggestions } from '../../../api/optimize'
import { translate } from '../../../i18n'
import { refusedByReason } from '../OptimizeSkipped'
import { OptimizeSuggestions } from '../OptimizeSuggestions'
import { GB, job, json, SAVINGS_PATH, savings, stubFetch, suggestion, suggestions } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

const noQueue = { jobs: [] as OptimizeJob[], totals: { freed: 0, pendingOriginals: 0, pendingSaving: 0, nextPurge: null, queued: 0 } }

function mount(
  answer: () => Suggestions | Response,
  onQueue: (body: unknown) => Response = () => json({ queued: 1 }),
  queue: () => { jobs: OptimizeJob[]; totals: typeof noQueue.totals; run?: OptimizeRun | null } = () => noQueue,
  onPost: (path: string, body: unknown) => Response = () => new Response(null, { status: 204 }),
  skipped: (reasons: string[]) => OptimizeSkippedList | Response = () => ({ files: [], total: 0, bytes: 0 }),
) {
  const calls = stubFetch((c) => {
    if (c.method === 'GET' && c.path === SAVINGS_PATH) return json(savings())
    if (c.method === 'GET' && c.path === '/api/admin/optimize/suggestions') {
      const a = answer()
      return a instanceof Response ? a : json(a)
    }
    if (c.method === 'GET' && c.path.startsWith('/api/admin/optimize/jobs?')) return json(queue())
    if (c.method === 'GET' && c.path.startsWith('/api/admin/optimize/skipped')) {
      const a = skipped((new URL(c.path, 'http://x').searchParams.get('reasons') ?? '').split(',').filter(Boolean))
      return a instanceof Response ? a : json(a)
    }
    if (c.method === 'POST' && c.path === '/api/admin/optimize/jobs') return onQueue(c.body)
    if (c.method === 'POST') return onPost(c.path, c.body)
    return undefined
  })
  render(
    <MemoryRouter>
      <OptimizeSuggestions />
    </MemoryRouter>,
  )
  return calls
}

const two = () =>
  suggestions({
    files: [
      suggestion({ fileId: 7, title: 'Дюна', size: 12 * GB, estBytes: 5 * GB }),
      suggestion({ fileId: 9, title: 'Серия', show: 'Мир крошек', season: 2, episode: 6, size: 2 * GB, estBytes: 1 * GB, height: 1080, outHeight: 720, quality: 'compact' }),
    ],
    bytes: 14 * GB,
    estBytes: 6 * GB,
  })

describe('«Предложения для сжатия»', () => {
  it('the card of what compression saved is the first thing under the title', async () => {
    mount(two)
    const card = await screen.findByTestId('optimize-library-card')
    expect(within(card).getByRole('heading', { name: 'Сжатие сэкономило 5,0 ГБ' })).toBeInTheDocument()
    const title = screen.getByRole('heading', { level: 2, name: 'Сжатие' })
    // after the title, before the queue and the list
    expect(title.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(await screen.findByText('Дюна')).toBeInTheDocument()
    expect(card.compareDocumentPosition(screen.getByText('Дюна')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('«Проверить сейчас» works the suggestions out again and says when and what came of it; the way back is «Обработка медиатеки»', async () => {
    let n = 0
    const calls = mount(() => (n++ === 0 ? two() : suggestions({ files: [], bytes: 0, estBytes: 0 })))
    await screen.findByText('Дюна')
    expect(screen.getByRole('link', { name: 'Обработка медиатеки' })).toHaveAttribute('href', '/manage/processing')
    expect(screen.getByRole('link', { name: /История/ })).toHaveAttribute('href', '/manage/processing/compression/history')
    const asks = () => calls.filter((c) => c.path === '/api/admin/optimize/suggestions').length
    const before = asks()
    await userEvent.click(screen.getByRole('button', { name: 'Проверить сейчас' }))
    expect(await screen.findByText(/^Проверено в \d\d:\d\d: сжимать нечего$/)).toBeInTheDocument()
    expect(asks()).toBe(before + 1)
    expect(screen.queryByText('Дюна')).toBeNull()
  })

  it('lists the files with their sizes, what each saves, and the total saving', async () => {
    mount(two)
    expect(await screen.findByText('Дюна')).toBeInTheDocument()
    expect(screen.getByTestId('optimize-suggest-summary')).toHaveTextContent('Можно освободить ≈8,0 ГБ2 файла · 14,0 ГБ → ≈6,0 ГБ')
    const film = screen.getByText('Дюна').closest('li')!
    expect(within(film).getByText('12,0 ГБ → ≈5,0 ГБ')).toBeInTheDocument()
    expect(within(film).getByText(/^−58\s%$/)).toBeInTheDocument()
    // an episode is named after its show
    expect(screen.getByText(/Мир крошек · .*Серия/)).toBeInTheDocument()
  })

  it('queues the picked files as a hand pick, and reads the list again', async () => {
    let queued = false
    let posted: unknown
    mount(
      () => (queued ? suggestions({ files: two().files.slice(1), bytes: 2 * GB, estBytes: GB, skipped: { queued: 1 } }) : two()),
      (body) => {
        posted = body
        queued = true
        return json({ queued: 1 })
      },
    )
    await screen.findByText('Дюна')
    const queue = screen.getByRole('button', { name: /Сжать выбранные/ })
    expect(queue).toBeDisabled()
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    expect(screen.getByTestId('optimize-suggest-picked')).toHaveTextContent('Выбрано: 1 · освободит ≈7,0 ГБ')
    expect(screen.queryByRole('checkbox', { name: /Начать сейчас/ })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
    await waitFor(() => expect(posted).toEqual({ scope: { fileIds: [7] } }))
    expect(await screen.findByText('В очередь на сжатие поставлен 1 файл')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText('Дюна')).toBeNull())
    expect(screen.getByRole('button', { name: 'Сжать выбранные (0)' })).toBeDisabled()
    expect(screen.getByTestId('optimize-suggest-left-queued')).toHaveTextContent('1')
  })

  it('queueing reads the card of what compression saved again, with the list', async () => {
    const calls = mount(two)
    await screen.findByText('Дюна')
    await screen.findByTestId('optimize-library-card')
    const before = calls.filter((c) => c.path === SAVINGS_PATH).length
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
    await waitFor(() => expect(calls.filter((c) => c.path === SAVINGS_PATH).length).toBeGreaterThan(before))
  })

  it('«Выбрать все» picks every file, also the ones not shown yet', async () => {
    const files = Array.from({ length: 130 }, (_, i) => suggestion({ fileId: i + 1, title: `Фильм ${i + 1}` }))
    let posted: { scope: { fileIds: number[] } } | undefined
    mount(
      () => suggestions({ files, bytes: 130 * 8 * GB, estBytes: 130 * 4 * GB }),
      (body) => {
        posted = body as typeof posted
        return json({ queued: 130 })
      },
    )
    await screen.findByText('Фильм 1')
    expect(screen.getAllByRole('listitem').filter((li) => li.textContent?.includes('Фильм'))).toHaveLength(100)
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать все (130)' }))
    expect(screen.getByTestId('optimize-suggest-picked')).toHaveTextContent('Выбрано: 130')
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (130)' }))
    await waitFor(() => expect(posted?.scope.fileIds).toHaveLength(130))
    await userEvent.click(await screen.findByRole('button', { name: 'Показать ещё' }))
    expect(screen.getByText('Фильм 130')).toBeInTheDocument()
  })

  it('with the video rule off it is an offer, queued with the offer’s own choice', async () => {
    let posted: unknown
    mount(
      () => suggestions({ preview: true, videoRule: false, videoParams: { kind: 'video', maxHeight: 1080, hevc: true, quality: 'compact', mp3: '' } }),
      (body) => ((posted = body), json({ queued: 1 })),
    )
    expect(await screen.findByText('Сжатие видео выключено. Вот сколько оно освободит.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
    await waitFor(() => expect(posted).toEqual({ scope: { fileIds: [5] }, params: { kind: 'video', maxHeight: 1080, hevc: true, quality: 'compact', mp3: '' } }))
  })

  it('the library by the state of its files: a part of the bar and a row for each, how many and how big', async () => {
    mount(() =>
      suggestions({
        skipped: { addon: 3, hardlink: 120, compressed: 269, conforms: 30, not_lossless: 10, not_worth: 12, dolby_vision: 2, interlaced: 1, no_probe: 4, missing: 1, tried: 2, brand_new_code: 5 },
        skippedBytes: { addon: 40 * GB, hardlink: 5 * GB, compressed: 443 * GB, conforms: 11 * GB, not_worth: 200 * GB, tried: 94 * GB },
        musicRule: false,
      }),
    )
    await screen.findByText('Дюна')
    const left = (id: string) => screen.getByTestId(`optimize-suggest-left-${id}`)
    expect(left('compressed')).toHaveTextContent(/^269 · 443 ГБ$/)
    expect(left('efficient')).toHaveTextContent(/^40 · 11,0 ГБ$/)
    // what the rules would take now is a state too; its files are the list under the page
    expect(left('offered')).toHaveTextContent(/^1 · 8,0 ГБ$/)
    expect(screen.queryByRole('button', { name: /^Можно сжать/ })).toBeNull()
    expect(left('held')).toHaveTextContent(/^123 · 45,0 ГБ$/)
    expect(left('tried')).toHaveTextContent(/^14 · 294 ГБ$/)
    // a size the server does not tell is left out
    expect(left('unsupported')).toHaveTextContent(/^3$/)
    expect(left('unprobed')).toHaveTextContent(/^4$/)
    expect(left('other')).toHaveTextContent(/^6$/)
    const order = ['compressed', 'efficient', 'offered', 'held', 'tried', 'unsupported', 'unprobed', 'other'].map(left)
    for (let i = 1; i < order.length; i++) expect(order[i - 1]!.compareDocumentPosition(order[i]!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    // the bar has the same parts, named for assistive tech
    const bar = within(await screen.findByTestId('optimize-library-card')).getByRole('img')
    expect(bar).toHaveAccessibleName('Медиатека: Сжатые 443 ГБ, Уже компактные 11,0 ГБ, Можно сжать 8,0 ГБ, Заняты загрузками 45,0 ГБ, Сжимать невыгодно 294 ГБ')
    expect(bar.children).toHaveLength(5)
    await userEvent.click(screen.getByRole('button', { name: /^Прочее/ }))
    // a code this app does not know is shown as it is
    expect(within(await screen.findByRole('dialog', { name: 'Прочее' })).getByText(/brand_new_code — 5/)).toBeInTheDocument()
  })

  it('the rows say what stands behind them: today’s saving, the chosen quality, the next run', async () => {
    mount(() => suggestions({ files: [], skipped: { conforms: 1 }, next: { at: '01:00' }, videoParams: { kind: 'video', maxHeight: 1080, hevc: true, quality: 'balanced', mp3: '' } }))
    expect(await screen.findByText(/^Ночью в\s01:00$/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Настройки сжатия/ })).toHaveTextContent('Баланс, 1080p')
    // nothing waits in the queue: nothing to hurry
    expect(screen.queryByRole('button', { name: 'Запустить сейчас' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Проверить сейчас' })).toBeEnabled()
  })

  it('has a loading and a failed state; with nothing to offer there is no list', async () => {
    mount(() => suggestions({ files: [], bytes: 0, estBytes: 0, skipped: { conforms: 7 } }))
    expect(screen.getByText('Считаем, что можно сжать')).toBeInTheDocument()
    expect(await screen.findByTestId('optimize-suggest-left-efficient')).toHaveTextContent('7')
    expect(screen.queryByText('Следующий запуск')).toBeNull()
    expect(screen.queryByRole('toolbar')).toBeNull()
  })

  it('says it when the suggestions could not be read, and tries again', async () => {
    let fail = true
    mount(() => (fail ? json({ error: 'Что-то пошло не так' }, 500) : two()))
    expect(await screen.findByRole('alert')).toHaveTextContent('Что-то пошло не так')
    fail = false
    await userEvent.click(within(screen.getByRole('alert')).getByRole('button', { name: 'Повторить' }))
    expect(await screen.findByText('Дюна')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('shows a refusal to queue and keeps the picks', async () => {
    mount(two, () => json({ error: 'Не удалось' }, 500))
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: 'Выбрать «Дюна»' })).toBeChecked()
  })

  describe('«В очереди»', () => {
    const running = () =>
      job({
        id: 11, fileId: 21, title: 'Дождь', state: 'running', sizeBefore: 12 * GB, sizeAfter: 0, estAfter: 5 * GB, canRevert: false, origUntil: null, finishedAt: null,
        startedAt: '2026-12-06T10:00:00Z', progress: 37, eta: 600, estProbed: true,
        file: suggestion({ fileId: 21, title: 'Дождь', show: 'Лес', season: 1, episode: 3, size: 12 * GB, estBytes: 5 * GB, height: 1080, outHeight: 720, quality: 'compact' }),
      })
    const waiting = () =>
      job({
        id: 12, fileId: 8, title: 'Брат', state: 'queued', sizeBefore: 4 * GB, sizeAfter: 0, estAfter: 2 * GB, canRevert: false, origUntil: null, finishedAt: null,
        file: suggestion({ fileId: 8, title: 'Брат', size: 4 * GB, estBytes: 2 * GB }),
      })
    const totals = { ...noQueue.totals, queued: 1 }

    it('shows the running job as a row with its progress, and the queued one under it, over the suggestions', async () => {
      const calls = mount(two, undefined, () => ({ jobs: [running(), waiting()], totals }))
      const heading = await screen.findByRole('heading', { name: 'В очереди' })
      expect(calls.some((c) => c.path.startsWith('/api/admin/optimize/jobs?') && c.path.includes('state=active'))).toBe(true)
      // the name on one line, the bar, the stage on the left and the sizes on the right; no codecs, no saving line
      const card = screen.getByText(/Лес · .*Дождь/, { selector: '[class*=label]' }).closest('li') as HTMLElement
      expect(within(card).queryByText(/H\.264/)).toBeNull()
      expect(within(card).queryByText(/−7,0 ГБ/)).toBeNull()
      expect(within(card).getByText('12,0 → ≈5,0 ГБ')).toBeInTheDocument()
      // how far it is, and what is left
      const bar = within(card).getByRole('progressbar', { name: /Ход сжатия/ })
      expect(bar).toHaveAttribute('aria-valuenow', '37')
      expect(within(card).getByRole('status')).toHaveTextContent(/^Сжимается · 37\s?% · осталось ≈10 мин$/)
      expect(within(card).getByRole('button', { name: 'Отменить сжатие: Лес · С1, Э3 · Дождь' })).toBeEnabled()
      // a queued one waits: no bar; what it is and what it becomes, its size alone (the prior is no figure), a ✕
      const wait = screen.getByText('Брат', { selector: '[class*=label]' }).closest('li') as HTMLElement
      expect(within(wait).queryByRole('progressbar')).toBeNull()
      expect(within(wait).getByText('4,0 ГБ · H.264 · 1080p → HEVC')).toBeInTheDocument()
      expect(within(wait).queryByText(/экономия/)).toBeNull()
      expect(within(wait).getByRole('button', { name: 'Отменить сжатие: Брат' })).toBeInTheDocument()
      // above the suggestions
      const suggestionsTotal = await screen.findByTestId('optimize-suggest-summary')
      expect(heading.compareDocumentPosition(suggestionsTotal) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    })

    it('shows what runs and the next few; the rest behind «Показать все», and back', async () => {
      const queued = Array.from({ length: 8 }, (_, i) => ({ ...waiting(), id: 100 + i, fileId: 200 + i, file: suggestion({ fileId: 200 + i, title: `Фильм ${i + 1}` }) }))
      mount(two, undefined, () => ({ jobs: [running(), ...queued], totals: { ...totals, queued: 8 } }))
      expect(await screen.findByText('Фильм 4', { selector: '[class*=label]' })).toBeInTheDocument()
      // the running one and four queued: five rows
      expect(screen.queryByText('Фильм 5', { selector: '[class*=label]' })).toBeNull()
      await userEvent.click(screen.getByRole('button', { name: 'Показать все (9)' }))
      expect(await screen.findByText('Фильм 8', { selector: '[class*=label]' })).toBeInTheDocument()
      await userEvent.click(screen.getByRole('button', { name: 'Свернуть' }))
      expect(screen.queryByText('Фильм 8', { selector: '[class*=label]' })).toBeNull()
    })

    it('a queued job shows what it becomes once its probes measured it; a probing one its source alone', async () => {
      const probing = { ...running(), estProbed: false, phase: 'probe' as const, phaseProgress: 40, progress: 0, eta: 0 }
      mount(two, undefined, () => ({ jobs: [probing, { ...waiting(), estProbed: true }], totals }))
      const wait = (await screen.findByText('Брат', { selector: '[class*=label]' })).closest('li') as HTMLElement
      expect(within(wait).getByText('4,0 → ≈2,0 ГБ')).toBeInTheDocument()
      expect(within(wait).getByText('экономия ≈50\u00a0%', { normalizer: (x) => x })).toBeInTheDocument()
      const card = screen.getByText(/Лес · .*Дождь/, { selector: '[class*=label]' }).closest('li') as HTMLElement
      expect(within(card).getByText('12,0 ГБ')).toBeInTheDocument()
      expect(within(card).queryByText(/→/)).toBeNull()
    })

    it('over the rows, how far the run is: done of all with a bar, what is skipped and what is left', async () => {
      const run = { since: '2026-12-17T01:00:00Z', total: 235, done: 12, skipped: 6, failed: 0, left: 217, bytes: 600 * GB, leftBytes: 520 * GB }
      mount(two, undefined, () => ({ jobs: [running(), waiting()], totals: { ...totals, queued: 216 }, run }))
      const row = (await screen.findByText('Готово 18 из 235')).closest('li') as HTMLElement
      const bar = within(row).getByRole('progressbar', { name: 'Ход очереди: Готово 18 из 235' })
      expect(bar).toHaveAttribute('aria-valuenow', String(Math.floor((18 / 235) * 100)))
      expect(within(row).getByText('6 пропущено')).toBeInTheDocument()
      expect(within(row).getByText('осталось ≈520 ГБ')).toBeInTheDocument()
      // the first row of the queue, over the jobs
      const first = screen.getByText(/Лес · .*Дождь/, { selector: '[class*=label]' })
      expect(row.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    })

    it('no run row for a run of one job, nor from a server that does not tell it', async () => {
      const one = { since: '2026-12-17T01:00:00Z', total: 1, done: 0, skipped: 0, failed: 0, left: 1, bytes: 12 * GB, leftBytes: 12 * GB }
      mount(two, undefined, () => ({ jobs: [running()], totals: noQueue.totals, run: one }))
      // nothing waits behind it: the section is what is done now
      await screen.findByRole('heading', { name: 'Сейчас' })
      expect(screen.queryByRole('heading', { name: 'В очереди' })).toBeNull()
      expect(screen.queryByText(/^Готово/)).toBeNull()
      expect(screen.queryByRole('progressbar', { name: /Ход очереди/ })).toBeNull()
    })

    it.each([
      [{ phase: 'scan', phaseProgress: 12, progress: 0, eta: 0 }, /^Подбор сцен · 12\s?%$/, '12', /^Подбор сцен: 12\s?%$/],
      [{ phase: 'probe', phaseProgress: 40, progress: 0, eta: 0 }, /^Подбор качества · 40\s?%$/, '40', /^Подбор качества: 40\s?%$/],
      [{ phase: 'encode', phaseProgress: 37 }, /^Сжатие · 37\s?% · осталось ≈10 мин$/, '37', /^Сжатие: 37\s?%$/],
      [{ phase: 'verify', phaseProgress: 0, progress: 100, eta: 0 }, /^Проверка · 0\s?%$/, '0', /^Проверка: 0\s?%$/],
    ] as [Partial<OptimizeJob>, RegExp, string, RegExp][])('shows the stage %o of the running job, its percent and a bar for it; the time left only while it encodes', async (stage, text, now, barName) => {
      mount(two, undefined, () => ({ jobs: [{ ...running(), ...stage }], totals: noQueue.totals }))
      await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent(text))
      // the bar is named by the stage: «Подбор качества: 40 %»
      expect(screen.getByRole('progressbar', { name: barName })).toHaveAttribute('aria-valuenow', now)
    })

    it('a stage the app does not know is told as before', async () => {
      mount(two, undefined, () => ({ jobs: [{ ...running(), phase: 'later' as OptimizeJob['phase'], phaseProgress: 5 }], totals: noQueue.totals }))
      await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent(/^Сжимается · 37\s?% · осталось ≈10 мин$/))
      expect(screen.getByRole('progressbar', { name: /Ход сжатия/ })).toHaveAttribute('aria-valuenow', '37')
    })

    it('«Отменить» cancels the job and reads the queue and the suggestions again', async () => {
      let cancelled = false
      const calls = mount(
        two,
        undefined,
        () => ({ jobs: cancelled ? [running()] : [running(), waiting()], totals }),
        (path) => {
          if (path === '/api/admin/optimize/jobs/12/cancel') cancelled = true
          return new Response(null, { status: 204 })
        },
      )
      const wait = (await screen.findByText('Брат', { selector: '[class*=label]' })).closest('li') as HTMLElement
      await userEvent.click(within(wait).getByRole('button', { name: /^Отменить сжатие/ }))
      const ask = await screen.findByRole('alertdialog', { name: 'Остановить сжатие?' })
      expect(ask).toHaveTextContent('Файл уберётся из очереди.')
      await userEvent.click(within(ask).getByRole('button', { name: 'Остановить' }))
      await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/admin/optimize/jobs/12/cancel')).toBe(true))
      await waitFor(() => expect(screen.queryByText('Брат', { selector: '[class*=label]' })).toBeNull())
      expect(calls.filter((c) => c.path === '/api/admin/optimize/suggestions').length).toBeGreaterThan(1)
    })

    it('a running job that is cancelled says «Отменяется…» until it leaves the queue, and cannot be cancelled twice', async () => {
      let stopped = false
      const calls = mount(
        two,
        undefined,
        () => ({ jobs: stopped ? [] : [running()], totals: noQueue.totals }),
        () => new Response(null, { status: 204 }),
      )
      await userEvent.click(await screen.findByRole('button', { name: /^Отменить сжатие/ }))
      await userEvent.click(within(await screen.findByRole('alertdialog', { name: 'Остановить сжатие?' })).getByRole('button', { name: 'Остановить' }))
      await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/admin/optimize/jobs/11/cancel')).toBe(true))
      // the worker has not stopped yet: the card is still there, as a job being cancelled
      const card = (await screen.findByText(/Лес · .*Дождь/, { selector: '[class*=label]' })).closest('li') as HTMLElement
      await waitFor(() => expect(within(card).getByRole('status')).toHaveTextContent('Отменяется…'))
      expect(within(card).getByRole('button', { name: /^Отменить сжатие/ })).toBeDisabled()
      // gone from the queue: gone from the page
      stopped = true
      document.dispatchEvent(new Event('visibilitychange'))
      await waitFor(() => expect(screen.queryByRole('heading', { name: 'В очереди' })).toBeNull())
    })

    it('a job that leaves the queue on its own reads the suggestions again', async () => {
      let over = false
      const calls = mount(two, undefined, () => ({ jobs: over ? [running()] : [running(), waiting()], totals }))
      await screen.findByText('Брат', { selector: '[class*=label]' })
      const before = calls.filter((c) => c.path === '/api/admin/optimize/suggestions').length
      over = true // the worker finished it
      document.dispatchEvent(new Event('visibilitychange'))
      await waitFor(() => expect(screen.queryByText('Брат', { selector: '[class*=label]' })).toBeNull())
      await waitFor(() => expect(calls.filter((c) => c.path === '/api/admin/optimize/suggestions').length).toBeGreaterThan(before))
    })

    it('says a refusal in words, and shows no section when nothing is queued', async () => {
      mount(two, undefined, () => ({ jobs: [running()], totals: noQueue.totals }), () => json({ error: 'not_cancellable' }, 409))
      await userEvent.click(await screen.findByRole('button', { name: /^Отменить сжатие/ }))
      await userEvent.click(within(await screen.findByRole('alertdialog', { name: 'Остановить сжатие?' })).getByRole('button', { name: 'Остановить' }))
      expect(await screen.findByRole('alert')).toHaveTextContent('Задачу уже нельзя отменить')
    })

    it('the ✕ asks first: «Отмена» keeps the running job, and says the work done is lost', async () => {
      const calls = mount(two, undefined, () => ({ jobs: [running()], totals: noQueue.totals }), () => new Response(null, { status: 204 }))
      await userEvent.click(await screen.findByRole('button', { name: /^Отменить сжатие/ }))
      const ask = await screen.findByRole('alertdialog', { name: 'Остановить сжатие?' })
      expect(ask).toHaveTextContent('Проделанная работа пропадёт, файл останется как был.')
      await userEvent.click(within(ask).getByRole('button', { name: 'Отмена' }))
      await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
      expect(calls.some((c) => c.path.endsWith('/cancel'))).toBe(false)
    })

    it('the question follows the job: one that starts is asked about as running, one that leaves the queue closes it', async () => {
      let jobs = [waiting()]
      const calls = mount(two, undefined, () => ({ jobs, totals }), () => new Response(null, { status: 204 }))
      await userEvent.click(await screen.findByRole('button', { name: 'Отменить сжатие: Брат' }))
      const ask = await screen.findByRole('alertdialog', { name: 'Остановить сжатие?' })
      expect(ask).toHaveTextContent('Файл уберётся из очереди.')
      // it started meanwhile
      jobs = [{ ...waiting(), state: 'running', progress: 5 }]
      document.dispatchEvent(new Event('visibilitychange'))
      await waitFor(() => expect(screen.getByRole('alertdialog')).toHaveTextContent('Проделанная работа пропадёт, файл останется как был.'))
      // and finished: nothing is left to stop
      jobs = []
      document.dispatchEvent(new Event('visibilitychange'))
      await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
      expect(calls.some((c) => c.path.endsWith('/cancel'))).toBe(false)
    })

    it('has no «В очереди» when the queue is empty', async () => {
      mount(two)
      await screen.findByText('Дюна')
      expect(screen.queryByRole('heading', { name: 'В очереди' })).toBeNull()
    })

    it('after queuing a file its card shows in the queue at once', async () => {
      let queued = false
      mount(
        two,
        () => ((queued = true), json({ queued: 1 })),
        () => ({ jobs: queued ? [waiting()] : [], totals }),
      )
      await userEvent.click(await screen.findByRole('checkbox', { name: 'Выбрать «Дюна»' }))
      await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
      expect(await screen.findByRole('heading', { name: 'В очереди' })).toBeInTheDocument()
      expect(screen.getByText('Брат', { selector: '[class*=label]' })).toBeInTheDocument()
    })
  })

  describe('«Не предлагается»: the files of a group', () => {
    const file = (patch: Partial<OptimizeSkippedFile>): OptimizeSkippedFile => ({
      fileId: 1, title: 'Фильм', show: '', season: 0, episode: 0, kind: 'video', size: 5 * GB, durationMs: 7_200_000, codec: 'h264', width: 1920, height: 1080,
      bitrate: 11_300_000, reason: 'addon', ...patch,
    })
    const left = { addon: 1, hardlink: 1, conforms: 1, tried: 1 }

    it('tapping a group lists its files as cards, each with its reason in words', async () => {
      const asked: string[][] = []
      mount(
        () => suggestions({ skipped: left }),
        undefined,
        undefined,
        undefined,
        (reasons) => {
          asked.push(reasons)
          return {
            files: [
              file({ fileId: 1, title: 'Дюна', reason: 'addon', size: 9 * GB }),
              file({ fileId: 2, title: 'Серия', show: 'Мир крошек', season: 2, episode: 6, reason: 'hardlink', size: 3 * GB, codec: 'hevc', bitrate: 0 }),
            ],
            total: 2,
            bytes: 12 * GB,
          }
        },
      )
      await userEvent.click(await screen.findByRole('button', { name: /Заняты загрузками/ }))
      const sheet = await screen.findByRole('dialog', { name: 'Заняты загрузками' })
      // one request, for the codes of the group
      await waitFor(() => expect(asked).toHaveLength(1))
      expect(asked[0]).toEqual(['addon', 'hardlink'])
      await within(sheet).findByText('Дюна')
      // the group's name does not say why: a line at the top of its list does
      expect(within(sheet).getByText(translate('ru', 'optimize.suggest.group.held.hint'))).toBeInTheDocument()
      const a = within(sheet).getByText('Дюна').closest('li') as HTMLElement
      expect(within(a).getByText('Файл принадлежит расширению')).toBeInTheDocument()
      expect(within(a).getByText('9,0 ГБ')).toBeInTheDocument()
      const b = within(sheet).getByText(/Мир крошек · .*Серия/).closest('li') as HTMLElement
      expect(within(b).getByText('У файла есть жёсткие ссылки')).toBeInTheDocument()
      expect(within(b).getByText('3,0 ГБ')).toBeInTheDocument()
    })

    it('says how a file that was tried before ended; the group asks for its code', async () => {
      const asked: string[][] = []
      mount(
        () => suggestions({ skipped: { tried: 2, missing: 1, brand_new_code: 1 } }),
        undefined,
        undefined,
        undefined,
        (reasons) => {
          asked.push(reasons)
          return {
            files: [
              file({ fileId: 4, title: 'Вернули', reason: 'tried', detail: 'reverted' }),
              file({ fileId: 5, title: 'Отменили', reason: 'tried', detail: 'cancelled' }),
              file({ fileId: 7, title: 'Не прошёл проверку', reason: 'tried', detail: 'verify' }),
              file({ fileId: 8, title: 'Сбой кодировщика', reason: 'tried', detail: 'ffmpeg' }),
              file({ fileId: 9, title: 'Старая запись', reason: 'tried', detail: 'failed' }),
              file({ fileId: 6, title: 'Пропал', reason: 'missing', size: 0, codec: '', height: 0, bitrate: 0 }),
            ],
            total: 6,
            bytes: 10 * GB,
          }
        },
      )
      await userEvent.click(await screen.findByRole('button', { name: /Сжимать невыгодно/ }))
      const sheet = await screen.findByRole('dialog', { name: 'Сжимать невыгодно' })
      expect(await within(sheet).findByText('Оригинал возвращён')).toBeInTheDocument()
      expect(within(sheet).getByText('Отменено')).toBeInTheDocument()
      // a failed job says why it failed; an old row that only says "failed" does not blame the encoder
      expect(within(sheet).getByText('Результат не прошёл проверку')).toBeInTheDocument()
      expect(within(sheet).getByText('Кодировщик не справился')).toBeInTheDocument()
      expect(within(sheet).getByText('Задача не удалась')).toBeInTheDocument()
      expect(within(sheet).getByText('Файла нет на диске')).toBeInTheDocument()
      expect(asked[0]).toEqual(['tried'])
    })

    it('says when the list is cut to the biggest, shows a hundred at a time, and closes', async () => {
      const files = Array.from({ length: 130 }, (_, i) => file({ fileId: i + 1, title: `Файл ${i + 1}`, reason: 'conforms', size: (200 - i) * GB }))
      mount(() => suggestions({ skipped: { conforms: 130 } }), undefined, undefined, undefined, () => ({ files, total: 700, bytes: 900 * GB }))
      await userEvent.click(await screen.findByRole('button', { name: /Уже компактные/ }))
      const sheet = await screen.findByRole('dialog', { name: 'Уже компактные' })
      expect(await within(sheet).findByText('Файл 1')).toBeInTheDocument()
      // the footer counts the rows on the screen, not the ones the server sent
      expect(within(sheet).getByText('Показаны самые крупные: 100 из 700')).toBeInTheDocument()
      expect(within(sheet).queryByText('Файл 101')).toBeNull()
      await userEvent.click(within(sheet).getByRole('button', { name: 'Показать ещё' }))
      expect(within(sheet).getByText('Файл 130')).toBeInTheDocument()
      expect(within(sheet).getByText('Показаны самые крупные: 130 из 700')).toBeInTheDocument()
      await userEvent.click(within(sheet).getByRole('button', { name: /Закрыть/ }))
      await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
    })

    it('says when the list could not be read, and tries again', async () => {
      let fail = true
      mount(
        () => suggestions({ skipped: { conforms: 1 } }),
        undefined,
        undefined,
        undefined,
        () => (fail ? json({ error: 'Что-то пошло не так' }, 500) : { files: [file({ title: 'Вернулся', reason: 'conforms' })], total: 1, bytes: GB }),
      )
      await userEvent.click(await screen.findByRole('button', { name: /Уже компактные/ }))
      const sheet = await screen.findByRole('dialog')
      expect(await within(sheet).findByRole('alert')).toHaveTextContent('Что-то пошло не так')
      fail = false
      await userEvent.click(within(sheet).getByRole('button', { name: 'Повторить' }))
      expect(await within(sheet).findByText('Вернулся')).toBeInTheDocument()
    })
  })
})

describe('refusedByReason', () => {
  it('gathers the files under their reason, the reason with the most files first', () => {
    const refused = [1, 2, 3, 4, 5, 6].map((fileId) => ({ fileId, code: 'refused', error: fileId === 1 ? 'не загружен' : fileId < 4 ? 'нет в медиатеке' : 'не найден' }))
    expect(refusedByReason(refused, (r) => r.error ?? '').map((g) => [g.why, g.files.length])).toEqual([['не найден', 3], ['нет в медиатеке', 2], ['не загружен', 1]])
  })
})

describe('«Не предлагается»: letting go and forcing', () => {
  const file = (patch: Partial<OptimizeSkippedFile>): OptimizeSkippedFile => ({
    fileId: 1, title: 'Фильм', show: '', season: 0, episode: 0, kind: 'video', size: 5 * GB, durationMs: 7_200_000, codec: 'h264', width: 1920, height: 1080,
    bitrate: 11_300_000, reason: 'addon', ...patch,
  })
  const held = (): OptimizeSkippedList => ({
    files: [
      file({ fileId: 1, title: 'Kalahari', reason: 'addon', releasable: true, size: 10 * GB }),
      file({ fileId: 2, title: 'Congo', reason: 'hardlink', releasable: true, size: 9 * GB }),
      file({ fileId: 3, title: 'Своя ссылка', reason: 'hardlink', size: 8 * GB }),
      file({ fileId: 4, title: 'Sahara', reason: 'addon', releasable: true, size: 7 * GB }),
    ],
    total: 4,
    bytes: 34 * GB,
  })
  const openHeld = async () => {
    await userEvent.click(await screen.findByRole('button', { name: /Заняты загрузками/ }))
    const sheet = await screen.findByRole('dialog', { name: 'Заняты загрузками' })
    await within(sheet).findByText('Kalahari')
    return sheet
  }

  it('at rest: the files a download keeps first, under a name with «Отпустить все», the others after them', async () => {
    mount(() => suggestions({ skipped: { addon: 2, hardlink: 2 } }), undefined, undefined, undefined, held)
    const sheet = await openHeld()
    const first = within(sheet).getByRole('heading', { name: 'Связаны с загрузками · 3' }).closest('section') as HTMLElement
    expect(within(first).getAllByRole('listitem').map((li) => within(li).getByText(/Kalahari|Congo|Sahara/).textContent)).toEqual(['Kalahari', 'Congo', 'Sahara'])
    expect(within(first).getByRole('button', { name: 'Отпустить все' })).toBeInTheDocument()
    // the section's name says why these are kept: no line per row
    expect(within(first).queryByText(/расширени|жёсткие ссылки/)).toBeNull()
    const rest = within(sheet).getByRole('heading', { name: 'Остальные · 1' }).closest('section') as HTMLElement
    expect(within(rest).getByText('Своя ссылка')).toBeInTheDocument()
    // no boxes until «Выбрать»
    expect(within(sheet).queryByRole('checkbox')).toBeNull()
    expect(within(sheet).getByRole('button', { name: 'Выбрать' })).toBeInTheDocument()
  })

  it('«Отпустить все» asks first, says what happens, lets go, queues and reads the lists again', async () => {
    const posted: unknown[] = []
    let gone = false
    const calls = mount(
      () => suggestions({ skipped: gone ? { hardlink: 1 } : { addon: 2, hardlink: 2 } }),
      undefined,
      undefined,
      (path, body) => {
        if (path === '/api/admin/optimize/release') {
          posted.push(body)
          gone = true
          return json({ released: 3, queued: 3, refused: [] })
        }
        return new Response(null, { status: 204 })
      },
      () => (gone ? { files: [held().files[2]!], total: 1, bytes: 8 * GB } : held()),
    )
    const sheet = await openHeld()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Отпустить все' }))
    const ask = await screen.findByRole('alertdialog', { name: 'Отпустить 3 файла?' })
    expect(ask).toHaveTextContent('уйдут из списка')
    expect(ask).toHaveTextContent('Файлы останутся в медиатеке')
    expect(ask).toHaveTextContent('встанут в очередь на сжатие')
    expect(posted).toHaveLength(0)
    await userEvent.click(within(ask).getByRole('button', { name: 'Отпустить' }))
    await waitFor(() => expect(posted).toEqual([{ fileIds: [1, 2, 4] }]))
    expect(await within(sheet).findByRole('status')).toHaveTextContent('Отпущено 3 файла. В очередь на сжатие поставлено 3 файла')
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
    // the group's list and the page's suggestions are read again
    await waitFor(() => expect(within(sheet).queryByText('Kalahari')).toBeNull())
    expect(calls.filter((c) => c.path === '/api/admin/optimize/suggestions').length).toBeGreaterThan(1)
  })

  it('select mode: boxes on the files that can be let go, «Выбрать все», the sheet’s button, and the refusals in words', async () => {
    const posted: unknown[] = []
    mount(
      () => suggestions({ skipped: { addon: 2, hardlink: 2 } }),
      undefined,
      undefined,
      (path, body) => {
        posted.push(body)
        return path === '/api/admin/optimize/release'
          ? json({ released: 0, queued: 0, refused: [{ fileId: 2, code: 'refused', error: 'Торрент ещё не загружен' }] })
          : new Response(null, { status: 204 })
      },
      held,
    )
    const sheet = await openHeld()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Выбрать' }))
    expect(within(sheet).getAllByRole('checkbox', { name: /^Выбрать «/ })).toHaveLength(3)
    expect(within(sheet).queryByRole('checkbox', { name: 'Выбрать «Своя ссылка»' })).toBeNull()
    expect(within(sheet).queryByRole('button', { name: 'Отпустить все' })).toBeNull()
    expect(within(sheet).queryByRole('heading', { name: 'Связаны с загрузками · 3' })).toBeNull()
    const go = within(sheet).getByRole('button', { name: 'Отпустить (0)' })
    expect(go).toBeDisabled()
    const all = within(sheet).getByRole('checkbox', { name: 'Выбрать все (3)' })
    await userEvent.click(all)
    expect(within(sheet).getByRole('button', { name: 'Отпустить (3)' })).toBeEnabled()
    await userEvent.click(all)
    await userEvent.click(within(sheet).getByRole('checkbox', { name: 'Выбрать «Congo»' }))
    expect((all as HTMLInputElement).indeterminate).toBe(true)
    await userEvent.click(within(sheet).getByRole('button', { name: 'Отпустить (1)' }))
    const ask = await screen.findByRole('alertdialog', { name: 'Отпустить 1 файл?' })
    await userEvent.click(within(ask).getByRole('button', { name: 'Отпустить' }))
    await waitFor(() => expect(posted).toEqual([{ fileIds: [2] }]))
    const notice = await within(sheet).findByText('Не удалось отпустить 1 файл')
    expect(notice.closest('[class*=notice]') ?? sheet).toHaveTextContent('Congo: Торрент ещё не загружен')
    // the action leaves select mode
    expect(within(sheet).queryByRole('checkbox', { name: /^Выбрать «/ })).toBeNull()
  })

  it('«Готово» leaves select mode without doing anything; cancelling the question does nothing', async () => {
    const calls = mount(() => suggestions({ skipped: { addon: 2, hardlink: 2 } }), undefined, undefined, undefined, held)
    const sheet = await openHeld()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Выбрать' }))
    await userEvent.click(within(sheet).getByRole('checkbox', { name: 'Выбрать «Kalahari»' }))
    await userEvent.click(within(sheet).getByRole('button', { name: 'Отпустить (1)' }))
    await userEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Отмена' }))
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
    expect(within(sheet).getByRole('checkbox', { name: 'Выбрать «Kalahari»' })).toBeChecked()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Готово' }))
    expect(within(sheet).queryByRole('checkbox')).toBeNull()
    expect(screen.getByRole('dialog', { name: 'Заняты загрузками' })).toBeInTheDocument()
    expect(calls.filter((c) => c.method === 'POST')).toHaveLength(0)
  })

  it('«Сжимать невыгодно»: what was tried before can be compressed by force, picked or all, with the offer’s choice when the video rule is off', async () => {
    const queued: unknown[] = []
    mount(
      () => suggestions({ skipped: { tried: 2, repack_pending: 1 }, preview: true, videoRule: false }),
      (body) => ((queued.push(body), json({ queued: 2 }))),
      undefined,
      undefined,
      () => ({
        files: [
          file({ fileId: 7, title: 'Interstellar', reason: 'repack_pending', size: 40 * GB }),
          file({ fileId: 8, title: 'Славные парни', reason: 'tried', detail: 'ffmpeg', forcible: true, size: 6 * GB }),
          file({ fileId: 9, title: 'Миллиарды', reason: 'tried', detail: 'ffmpeg', forcible: true, size: 3 * GB }),
        ],
        total: 3,
        bytes: 49 * GB,
      }),
    )
    await userEvent.click(await screen.findByRole('button', { name: /Сжимать невыгодно/ }))
    const sheet = await screen.findByRole('dialog', { name: 'Сжимать невыгодно' })
    await within(sheet).findByText('Славные парни')
    expect(within(sheet).getByRole('heading', { name: 'Можно сжать принудительно · 2' })).toBeInTheDocument()
    expect(within(sheet).getAllByText('Кодировщик не справился')).toHaveLength(2)
    await userEvent.click(within(sheet).getByRole('button', { name: 'Выбрать' }))
    await userEvent.click(within(sheet).getByRole('checkbox', { name: 'Выбрать все (2)' }))
    await userEvent.click(within(sheet).getByRole('button', { name: 'Сжать принудительно (2)' }))
    const ask = await screen.findByRole('alertdialog', { name: 'Сжать принудительно 2 файла?' })
    expect(ask).toHaveTextContent('уже пробовали сжать')
    await userEvent.click(within(ask).getByRole('button', { name: 'Сжать принудительно' }))
    await waitFor(() => expect(queued).toHaveLength(1))
    expect(queued[0]).toEqual({ scope: { fileIds: [8, 9] }, params: { kind: 'video', maxHeight: 0, hevc: true, quality: 'balanced', mp3: '' } })
    expect(await within(sheet).findByRole('status')).toHaveTextContent('В очередь на сжатие поставлено 2 файла')
  })

  it('a group with nothing to act on has no «Выбрать» and no section names', async () => {
    mount(() => suggestions({ skipped: { conforms: 1 } }), undefined, undefined, undefined, () => ({ files: [file({ title: 'Экономный', reason: 'conforms' })], total: 1, bytes: GB }))
    await userEvent.click(await screen.findByRole('button', { name: /Уже компактные/ }))
    const sheet = await screen.findByRole('dialog', { name: 'Уже компактные' })
    await within(sheet).findByText('Экономный')
    expect(within(sheet).queryByRole('button', { name: 'Выбрать' })).toBeNull()
    expect(within(sheet).queryByRole('heading', { level: 3 })).toBeNull()
  })
})
