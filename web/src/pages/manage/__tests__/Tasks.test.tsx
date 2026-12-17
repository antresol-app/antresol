// «Задачи»: the background work in one place, read from /api/admin/tasks —
// the scan, the cleaned voice-overs and each worker with how much is done,
// whether it runs and why it stands still; a row opens its settings. A heavy
// task says what it waits for in the queue, and a waiting one has «Запустить
// сейчас» («Вернуть в расписание» once pressed).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { TaskQueue } from '../../../api/heavy'
import type { RunningJob, TasksView } from '../../../api/types'
import { t } from '../../../i18n'
import en from '../../../i18n/en/manageLibrary'
import ru from '../../../i18n/ru/manageLibrary'
import { SettingsIcon } from '../../../ui/SettingsIcon'
import { RUN_NOW_REREAD_MS, RUNNING_POLL_MS, Tasks, TASKS_POLL_MS, runningLine, runningTitle, workerLine } from '../Tasks'

const json = (b: unknown) => new Response(JSON.stringify(b), { status: 200, headers: { 'Content-Type': 'application/json' } })

function Where() {
  return <span data-testid="where">{useLocation().pathname}</span>
}

const view: TasksView = {
  scan: { running: true, queued: false, movies: 0, episodes: 0, albums: 0, tracks: 0, books: 0, audiobooks: 0, comics: 0, files: 0, skipped: 0, removed: 0 },
  voclean: { done: 401, queued: 1138, failed: 0, notEligible: 57, backfill: true },
  workers: [
    { id: 'trickplay', running: false, done: 120, total: 3400, state: 'full' },
    { id: 'segments', running: true, done: 10, total: 40 },
    { id: 'loudness', running: false, done: 0, total: 0, lastRun: new Date().toISOString() },
  ],
}

afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

describe('«Задачи»', () => {
  it('shows every background job with its progress and opens its settings', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json(view)))
    render(
      <MemoryRouter initialEntries={['/manage/processing']}>
        <Routes>
          <Route path="/manage/processing" element={<Tasks />} />
          <Route path="*" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    )
    expect(await screen.findByText('Сканирование медиатеки')).toBeInTheDocument()
    expect(screen.getByText('Идёт сейчас')).toBeInTheDocument()
    expect(screen.getByText('Готово 401 · в очереди 1138 · ошибки 0 · не подходят 57 · вся медиатека')).toBeInTheDocument()
    expect(screen.getByText('Готово 120 из 3400 · место закончилось')).toBeInTheDocument()
    expect(screen.getByText('Готово 10 из 40 · идёт сейчас')).toBeInTheDocument()
    expect(screen.getByText(/^Делать нечего · последний проход/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Кадры для перемотки/ }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/settings/processing')
  })

  it('says what a long job is on, what it waits for and what failed', () => {
    const base = { id: 'transcripts', done: 2, total: 12 }
    expect(workerLine({ ...base, running: true, now: 'Старик и море', nowPercent: 40 }, t)).toBe('Готово 2 из 12 · идёт сейчас · «Старик и море»: 40\u00a0%')
    expect(workerLine({ ...base, running: false, state: 'waiting', error: 'stt: 429 Too Many Requests', lastRun: new Date().toISOString() }, t)).toMatch(
      /^Готово 2 из 12 · ждёт сервис · последний проход .+ · Ошибка: stt: 429 Too Many Requests$/,
    )
  })

  it('names the transcripts and opens the AI settings', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({ workers: [{ id: 'transcripts', running: false, done: 1, total: 2 }] })))
    render(
      <MemoryRouter initialEntries={['/manage/processing']}>
        <Routes>
          <Route path="/manage/processing" element={<Tasks />} />
          <Route path="*" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    )
    await userEvent.click(await screen.findByRole('button', { name: /Расшифровки аудиокниг/ }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/settings/ai')
  })

  it('names the library compression and opens its page', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({ workers: [{ id: 'optimize', running: true, done: 3, total: 10 }] })))
    render(
      <MemoryRouter initialEntries={['/manage/processing']}>
        <Routes>
          <Route path="/manage/processing" element={<Tasks />} />
          <Route path="*" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    )
    await userEvent.click(await screen.findByRole('button', { name: /Сжатие медиатеки/ }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/processing/compression')
  })

  it('says a worker that never ran', () => {
    expect(workerLine({ id: 'x', running: false, done: 0, total: 0 }, t)).toBe('Ещё не запускалась')
  })
})

describe('«Задачи»: the heavy tasks’ queue', () => {
  const line = (queue: TaskQueue) => workerLine({ id: 'trickplay', running: true, done: 120, total: 3400, queue }, t)

  it('says what each state waits for', () => {
    expect(line({ state: 'running' })).toBe('Готово 120 из 3400 · идёт сейчас')
    expect(line({ state: 'queued' })).toBe('Готово 120 из 3400 · ждёт очереди')
    expect(line({ state: 'window', startsAt: '01:00' })).toBe('Готово 120 из 3400 · ждёт окна, начнёт в\u00a001:00')
    expect(line({ state: 'window', startsAt: '01:00', startsDay: 4 })).toBe('Готово 120 из 3400 · ждёт окна, начнёт в четверг в\u00a001:00')
    expect(line({ state: 'window', startsAt: '23:30', startsDay: 0 })).toBe('Готово 120 из 3400 · ждёт окна, начнёт в воскресенье в\u00a023:30')
    // no window opens that can be named
    expect(line({ state: 'window' })).toBe('Готово 120 из 3400 · ждёт окна')
    expect(line({ state: 'playback' })).toBe('Готово 120 из 3400 · пауза: идёт просмотр')
    // under «Run Now» between two jobs: no state, the worker's own words
    expect(line({ urgent: true })).toBe('Готово 120 из 3400 · идёт сейчас')
  })

  it('says the queue’s state in place of the worker’s, and starts a line with a capital', () => {
    expect(workerLine({ id: 'trickplay', running: true, done: 1, total: 2, state: 'full', queue: { state: 'queued' } }, t)).toBe('Готово 1 из 2 · ждёт очереди')
    expect(workerLine({ id: 'optimize', running: true, done: 0, total: 0, queue: { state: 'window', startsAt: '01:00' } }, t)).toBe('Ждёт окна, начнёт в\u00a001:00')
  })

  it('never leaves the time alone on the next line', () => {
    for (const catalog of [ru, en]) {
      expect(catalog['tasks.queue.window']).toMatch(/\S\u00a0\{at\}/)
      expect(catalog['tasks.queue.windowDay']).toMatch(/\S\u00a0\{at\}/)
    }
  })

  /** The server: `view` as it is, `after` once a button was pressed. */
  function mount(view: TasksView, after: TasksView = view, answer = 204) {
    const calls: string[] = []
    let pressed = false
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? 'GET'
        calls.push(`${method} ${String(input)}`)
        if (method === 'GET') return json(pressed ? after : view)
        pressed = answer === 204
        return answer === 204 ? new Response(null, { status: 204 }) : new Response(JSON.stringify({ error: 'Задача не найдена' }), { status: answer })
      }),
    )
    render(
      <MemoryRouter initialEntries={['/manage/processing']}>
        <Routes>
          <Route path="/manage/processing" element={<Tasks />} />
          <Route path="*" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    )
    return calls
  }
  const item = (label: string) => within(screen.getByText(label).closest('li')!)
  const worker = (id: string, queue?: TaskQueue) => ({ id, running: Boolean(queue), done: 1, total: 4, queue })

  it('a waiting task has «Запустить сейчас», an urgent one «Вернуть в расписание», the others no button', async () => {
    mount({
      voclean: { done: 5, queued: 7, failed: 0, notEligible: 0, backfill: false },
      vocleanQueue: { state: 'window', startsAt: '01:00' },
      workers: [
        worker('trickplay', { state: 'queued' }),
        worker('segments', { state: 'playback' }),
        worker('loudness', { state: 'running', urgent: true }),
        worker('transcripts', { state: 'running' }),
        worker('optimize'),
        worker('vofit', { urgent: true }),
      ],
    })
    await screen.findByText('Кадры для перемотки')
    expect(item('Очищенные озвучки').getByText('Готово 5 · в очереди 7 · ошибки 0 · не подходят 0 · ждёт окна, начнёт в 01:00')).toBeInTheDocument()
    for (const name of ['Очищенные озвучки', 'Кадры для перемотки', 'Поиск заставок и титров']) {
      expect(item(name).getByRole('button', { name: 'Запустить сейчас' }), name).toBeInTheDocument()
      expect(item(name).queryByRole('button', { name: 'Вернуть в расписание' }), name).toBeNull()
    }
    for (const name of ['Выравнивание громкости музыки', 'Подгонка озвучки']) {
      expect(item(name).getByRole('button', { name: 'Вернуть в расписание' }), name).toBeInTheDocument()
      expect(item(name).queryByRole('button', { name: 'Запустить сейчас' }), name).toBeNull()
    }
    for (const name of ['Расшифровки аудиокниг', 'Сжатие медиатеки']) {
      expect(item(name).queryByRole('button', { name: /Запустить сейчас|Вернуть в расписание/ }), name).toBeNull()
    }
    // a task without a settings screen has the button alone; a row without a button stays a link
    expect(item('Выравнивание громкости музыки').getAllByRole('button')).toHaveLength(1)
    expect(item('Подгонка озвучки').getAllByRole('button')).toHaveLength(1)
    expect(item('Сжатие медиатеки').getByRole('button')).toHaveTextContent('Сжатие медиатеки')
    // how much is done is the row's bar, a row with a button or without; the button is a round one on the row's first line
    expect(item('Кадры для перемотки').getByRole('progressbar')).toHaveAttribute('aria-valuenow', '25')
    expect(item('Сжатие медиатеки').getByRole('progressbar')).toBeInTheDocument()
    expect(item('Кадры для перемотки').getByRole('button', { name: 'Запустить сейчас' })).toHaveAttribute('data-row-compact')
  })

  it('«Запустить сейчас» posts, and the row is read again at once', async () => {
    const before: TasksView = { workers: [worker('trickplay', { state: 'window', startsAt: '01:00' })] }
    const calls = mount(before, { workers: [worker('trickplay', { state: 'running', urgent: true })] })
    await userEvent.click(await screen.findByRole('button', { name: 'Запустить сейчас' }))
    // long before the next poll
    expect(await screen.findByRole('button', { name: 'Вернуть в расписание' }, { timeout: 2000 })).toBeEnabled()
    expect(calls.slice(0, 3)).toEqual(['GET /api/admin/tasks', 'POST /api/admin/tasks/trickplay/run', 'GET /api/admin/tasks'])
  })

  it('after «Запустить сейчас» the tasks are read once more, a second later', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const calls: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (_: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? 'GET'
        calls.push(method)
        if (method !== 'GET') return new Response(null, { status: 204 })
        // the read right after the press comes before the worker has its turn
        const state = calls.filter((c) => c === 'GET').length < 3 ? 'queued' : 'running'
        return json({ workers: [worker('trickplay', { state })] })
      }),
    )
    render(
      <MemoryRouter>
        <Tasks />
      </MemoryRouter>,
    )
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    await user.click(await screen.findByRole('button', { name: 'Запустить сейчас' }))
    await waitFor(() => expect(calls).toEqual(['GET', 'POST', 'GET']))
    await act(() => vi.advanceTimersByTimeAsync(RUN_NOW_REREAD_MS))
    await waitFor(() => expect(screen.getByText('Готово 1 из 4 · идёт сейчас')).toBeInTheDocument())
    // once: the next read is the poll's
    await act(() => vi.advanceTimersByTimeAsync(RUN_NOW_REREAD_MS))
    expect(calls).toEqual(['GET', 'POST', 'GET', 'GET'])
  })

  it('draws the voice-over fit with a tile of its own, not that of «Тяжёлые задачи»', async () => {
    mount({ workers: [worker('vofit')] })
    const tile = (await screen.findByText('Подгонка озвучки')).closest('li')!.querySelector('svg')!
    const heavy = render(<SettingsIcon glyph="sliders" tint="indigo" />).container.querySelector('svg')!
    expect(tile.innerHTML).not.toBe(heavy.innerHTML)
  })

  it('«Вернуть в расписание» deletes, for the voice-overs too', async () => {
    const voclean = { done: 5, queued: 7, failed: 0, notEligible: 0, backfill: false }
    const calls = mount(
      { voclean, vocleanQueue: { state: 'running', urgent: true }, workers: [] },
      { voclean, vocleanQueue: { state: 'queued' }, workers: [] },
    )
    await userEvent.click(await screen.findByRole('button', { name: 'Вернуть в расписание' }))
    expect(await screen.findByRole('button', { name: 'Запустить сейчас' }, { timeout: 2000 })).toBeEnabled()
    expect(calls).toContain('DELETE /api/admin/tasks/voclean/run')
  })

  it('a refused press says why and the page goes on', async () => {
    const view: TasksView = { workers: [worker('trickplay', { state: 'queued' })] }
    const calls = mount(view, view, 404)
    await userEvent.click(await screen.findByRole('button', { name: 'Запустить сейчас' }))
    expect(await screen.findByText('Задача не найдена')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Запустить сейчас' })).toBeEnabled())
    expect(calls.filter((c) => c.startsWith('GET'))).toHaveLength(2)
    // the next read keeps the reason on screen
    expect(screen.getByText('Задача не найдена')).toBeInTheDocument()
  })

  it('the chevron of a row with a button opens the task’s settings', async () => {
    mount({ workers: [worker('trickplay', { state: 'queued' })] })
    await userEvent.click(await screen.findByRole('button', { name: 'Настройки: Кадры для перемотки' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/settings/processing')
  })

  it('says what the heavy tasks do', async () => {
    mount({ workers: [] })
    expect(await screen.findByText('Тяжёлые задачи идут по очереди с самым низким приоритетом и ждут, пока кто-то смотрит.')).toBeInTheDocument()
  })
})

describe('«Задачи → Сейчас»', () => {
  const long = 'Очень длинное название фильма, которое не помещается в одну строку на телефоне никак'
  const running: RunningJob[] = [
    { id: 'hls:a', kind: 'playback', title: 'Сериал', subtitle: 'Пилот', season: 2, episode: 3, mode: 'transcode', hw: 'qsv', height: 720, speed: 2.46,
      user: 'Анна', device: 'iPhone', positionSec: 750, durationSec: 2700, percent: 27.7, link: '/item/9' },
    { id: 'direct:1:7', kind: 'playback', title: long, mode: 'direct', user: 'Папа', device: 'Safari, Mac', link: '/item/7' },
    { id: 'copy:c1', kind: 'deviceCopy', title: 'Дюна', mode: 'transcode', hw: 'none', user: 'Анна', device: 'iPad', percent: 40, etaSec: 600, link: '/item/5' },
    { id: 'copy:c2', kind: 'deviceCopy', title: 'Интерстеллар', mode: 'copy', state: 'queued', percent: 0 },
    { id: 'download:1', kind: 'download', title: 'Брат', mode: 'original', bytesDone: 1.5 * 1024 ** 3, bytesTotal: 3 * 1024 ** 3, bytesPerSec: 12 * 1024 ** 2, percent: 50, device: 'Pixel' },
    { id: 'optimize:2', kind: 'optimize', title: 'Аватар', percent: 63, etaSec: 1500, bytesTotal: 8 * 1024 ** 3, link: '/manage/processing/compression' },
    { id: 'voclean:4', kind: 'voclean', title: 'Сериал', season: 1, episode: 1, link: '/manage/settings/processing' },
    { id: 'addon:downloads:a', kind: 'addon', title: 'Дюна: Часть вторая', subtitle: '12 источников', bytesDone: 1024 ** 3, bytesTotal: 4 * 1024 ** 3, percent: 25, link: '/addons/downloads/a' },
    { id: 'scan', kind: 'scan', title: '', link: '/manage/settings/library' },
  ]

  function show(v: TasksView) {
    const fetcher = vi.fn(async () => json(v))
    vi.stubGlobal('fetch', fetcher)
    render(
      <MemoryRouter initialEntries={['/manage/processing']}>
        <Routes>
          <Route path="/manage/processing" element={<Tasks />} />
          <Route path="*" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    )
    return fetcher
  }

  it('lists each piece of work with its title, details and bar, and a row opens its page', async () => {
    show({ workers: [], running })
    expect(await screen.findByRole('heading', { name: 'Сейчас' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Обработка медиатеки' })).toBeInTheDocument()
    const row = (label: string) => within(screen.getByText(label).closest('li')!)
    expect(row('Сериал · С2, Э3').getByText('Перекодирование в 720p, Quick Sync · ×2,5 · Анна, iPhone · 12:30 из 45:00 · «Пилот»')).toBeInTheDocument()
    expect(row('Сериал · С2, Э3').getByRole('progressbar', { name: '«Сериал · С2, Э3»: просмотрено' })).toHaveAttribute('aria-valuenow', '27')
    expect(row(long).getByText('Напрямую · Папа, Safari, Mac')).toBeInTheDocument()
    expect(row('Дюна').getByText('Копия для скачивания · перекодирование, процессор · Анна, iPad · осталось ≈10 мин')).toBeInTheDocument()
    expect(row('Дюна').getByText(/^40\s%$/)).toBeInTheDocument()
    expect(row('Интерстеллар').getByText('Копия для скачивания · без перекодирования · ждёт очереди')).toBeInTheDocument()
    expect(row('Интерстеллар').queryByRole('progressbar')).toBeNull()
    expect(row('Брат').getByText('Скачивание на устройство · исходный файл · 1,5 ГБ из 3,0 ГБ · 12,0 МБ/с · Pixel')).toBeInTheDocument()
    expect(row('Аватар').getByText('Сжатие медиатеки · 8,0 ГБ · осталось ≈25 мин')).toBeInTheDocument()
    expect(row('Сериал · С1, Э1').getByText('Очищенные озвучки')).toBeInTheDocument()
    expect(row('Дюна: Часть вторая').getByText('Загрузка расширения · 12 источников · 1,0 ГБ из 4,0 ГБ')).toBeInTheDocument()
    expect(row('Сканирование медиатеки').getByRole('link')).toHaveAttribute('href', '/manage/settings/library')
    await userEvent.click(screen.getByRole('link', { name: /Аватар/ }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/processing/compression')
  })

  it('a row without a page is not a link; a long title is clamped to a line, its details to two', async () => {
    show({ workers: [], running: [{ id: 'x', kind: 'download', title: long, mode: 'copy', bytesDone: 1, bytesTotal: 4, percent: 25 }] })
    const label = await screen.findByText(long)
    const li = label.closest('li')!
    expect(within(li).queryByRole('link')).toBeNull()
    expect(label.className).toMatch(/clampOne/)
    expect(within(li).getByText(/^Скачивание на устройство · готовая копия/).className).toMatch(/clampTwo/)
  })

  it('says when nothing runs, and reads again every 5 s; every 2 s while something runs', async () => {
    const setInterval = vi.spyOn(window, 'setInterval')
    show({ workers: [], running: [] })
    expect(await screen.findByText('Сейчас ничего не выполняется')).toBeInTheDocument()
    expect(setInterval.mock.calls.some((c) => c[1] === TASKS_POLL_MS)).toBe(true)
    cleanup()
    setInterval.mockClear()
    show({ workers: [], running: [running[0]!] })
    await screen.findByText('Сериал · С2, Э3')
    await waitFor(() => expect(setInterval.mock.calls.some((c) => c[1] === RUNNING_POLL_MS)).toBe(true))
    setInterval.mockRestore()
  })

  it('an older server without «running» shows nothing runs', async () => {
    show({ workers: [] })
    expect(await screen.findByText('Сейчас ничего не выполняется')).toBeInTheDocument()
  })

  it('names the work in English too', () => {
    const tEn = (k: string, p?: Record<string, string | number>) => {
      let v = (en as Record<string, unknown>)[k] as string
      for (const [n, x] of Object.entries(p ?? {})) v = v.replace(`{${n}}`, String(x))
      return v
    }
    expect(tEn('tasks.now.none')).toBe('Nothing is running right now')
    expect(runningTitle(running[0]!, t)).toBe('Сериал · С2, Э3')
    expect(runningLine({ id: 's', kind: 'scan', title: '' }, t)).toBe('')
    // the compression's stage after its name; a stage this app does not know is left out
    const opt = { id: 'optimize:2', kind: 'optimize', title: 'Аватар', percent: 40, bytesTotal: 8 * 1024 ** 3 }
    expect(runningLine({ ...opt, phase: 'probe' }, t)).toBe('Сжатие медиатеки · Подбор качества · 8,0 ГБ')
    expect(runningLine({ ...opt, phase: 'later' }, t)).toBe('Сжатие медиатеки · 8,0 ГБ')
    expect(Object.keys(ru).filter((k) => k.startsWith('tasks.now.')).sort()).toEqual(Object.keys(en).filter((k) => k.startsWith('tasks.now.')).sort())
  })
})
