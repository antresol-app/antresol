// «Задачи»: the background work in one place, read from /api/admin/tasks. A
// row says a word only when it matters now and opens the task's page; a heavy
// task's «Запустить сейчас» («Вернуть в расписание» once pressed) is on that
// page (TaskRunRows), on the compression's and on the voice-overs' (TaskRunGroup).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { TaskQueue } from '../../../api/heavy'
import type { LibraryStatus, RunningJob, TasksView } from '../../../api/types'
import { t } from '../../../i18n'
import en from '../../../i18n/en/manageLibrary'
import ru from '../../../i18n/ru/manageLibrary'
import { SettingsIcon } from '../../../ui/SettingsIcon'
import { TaskPage } from '../TaskPage'
import { RUN_NOW_REREAD_MS, RUNNING_POLL_MS, scanValue, TaskRunGroup, Tasks, TASKS_POLL_MS, runningLine, runningTitle, vocleanValue, workerValue } from '../Tasks'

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

function mountList(v: TasksView) {
  vi.stubGlobal('fetch', vi.fn(async () => json(v)))
  render(
    <MemoryRouter initialEntries={['/manage/processing']}>
      <Routes>
        <Route path="/manage/processing" element={<Tasks />} />
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  )
}

describe('«Задачи»', () => {
  it('a row per background job, with a word only for what matters now, opens the task’s page', async () => {
    mountList(view)
    const row = async (name: string) => (await screen.findByText(name)).closest('li')!
    expect(await row('Сканирование медиатеки')).toHaveTextContent('Идёт')
    expect(await row('Очищенные озвучки')).toHaveTextContent('Осталось 1 138')
    expect(await row('Кадры для перемотки')).toHaveTextContent('Нет места')
    expect(await row('Заставки и титры')).toHaveTextContent('Идёт')
    // all is done: the name alone
    expect(await row('Громкость музыки')).toHaveTextContent(/^Громкость музыки$/)
    expect(screen.queryByRole('progressbar')).toBeNull()
    await userEvent.click(screen.getByRole('link', { name: /Кадры для перемотки/ }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/processing/task/trickplay')
  })

  it.each([
    ['Расшифровки аудиокниг', 'transcripts', '/manage/processing/task/transcripts'],
    ['Сжатие медиатеки', 'optimize', '/manage/processing/compression'],
  ])('names «%s» and opens its page', async (name, id, to) => {
    mountList({ workers: [{ id, running: true, done: 1, total: 2 }] })
    await userEvent.click(await screen.findByRole('link', { name: new RegExp(name) }))
    expect(screen.getByTestId('where')).toHaveTextContent(to)
  })

  it('the voice-overs’ row opens their page, and «Настройки обработки» the settings', async () => {
    mountList({ voclean: { done: 1, queued: 0, failed: 0, notEligible: 0, backfill: false }, workers: [] })
    await userEvent.click(await screen.findByRole('link', { name: /Очищенные озвучки/ }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/processing/voclean')
    cleanup()
    mountList({ workers: [] })
    await userEvent.click(await screen.findByRole('link', { name: 'Настройки обработки' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/settings/processing')
  })

  it('draws the voice-over fit with a tile of its own, not that of «Тяжёлые задачи»', async () => {
    mountList({ workers: [{ id: 'vofit', running: false, done: 0, total: 0 }] })
    const tile = (await screen.findByText('Подгонка озвучки')).closest('li')!.querySelector('svg')!
    const heavy = render(<SettingsIcon glyph="sliders" tint="indigo" />).container.querySelector('svg')!
    expect(tile.innerHTML).not.toBe(heavy.innerHTML)
  })
})

describe('workerValue, scanValue, vocleanValue', () => {
  const worker = (patch: Partial<Parameters<typeof workerValue>[0]> = {}) => workerValue({ id: 'trickplay', running: false, done: 1, total: 2, ...patch }, t)

  it('says what each state of the queue waits for', () => {
    const value = (queue: TaskQueue) => worker({ running: true, queue }).text
    expect(value({ state: 'running' })).toBe('Идёт')
    expect(value({ state: 'queued' })).toBe('В очереди')
    expect(value({ state: 'window', startsAt: '01:00' })).toBe('В\u00a001:00')
    expect(value({ state: 'window', startsAt: '01:00', startsDay: 4 })).toBe('Чт,\u00a001:00')
    expect(value({ state: 'window', startsAt: '23:30', startsDay: 0 })).toBe('Вс,\u00a023:30')
    // no window opens that can be named
    expect(value({ state: 'window' })).toBe('По расписанию')
    expect(value({ state: 'playback' })).toBe('Пауза')
    // under «Run Now» between two jobs: no state, the worker's own word
    expect(value({ urgent: true })).toBe('Идёт')
  })

  it('puts a problem first, in the warning tone; nothing when all is done', () => {
    expect(worker({ running: true, state: 'full', queue: { state: 'queued' } })).toEqual({ text: 'Нет места', tone: 'warning' })
    expect(worker({ state: 'offline' })).toEqual({ text: 'Диск недоступен', tone: 'warning' })
    expect(worker({ state: 'waiting' })).toEqual({ text: 'Сервис не отвечает', tone: 'warning' })
    expect(worker({ state: 'off' })).toEqual({ text: 'Выключено' })
    expect(worker({ error: 'stt: 429' })).toEqual({ text: 'Ошибка', tone: 'warning' })
    expect(worker({ lastRun: new Date().toISOString() })).toEqual({ text: '' })
  })

  it('the scan: running, waiting, failed or nothing', () => {
    const scan = (patch: Partial<LibraryStatus>) => scanValue({ ...view.scan!, running: false, ...patch }, t)
    expect(scan({ running: true })).toEqual({ text: 'Идёт' })
    expect(scan({ queued: true })).toEqual({ text: 'В очереди' })
    expect(scan({ error: 'disk' })).toEqual({ text: 'Ошибка', tone: 'warning' })
    expect(scan({})).toEqual({ text: '' })
  })

  it('the voice-overs: how many are left, nothing when none', () => {
    expect(vocleanValue({ ...view.voclean!, queued: 7 }, t)).toEqual({ text: 'Осталось 7' })
    expect(vocleanValue({ ...view.voclean!, queued: 0, failed: 3 }, t)).toEqual({ text: '' })
  })

  it('never leaves the time alone on the next line', () => {
    for (const catalog of [ru, en]) {
      expect(catalog['tasks.queue.window']).toMatch(/\S\u00a0\{at\}/)
      expect(catalog['tasks.queue.windowDay']).toMatch(/\S\u00a0\{at\}/)
    }
  })
})

describe('the heavy tasks’ queue: the button on the task’s page', () => {
  /** The server: `view` as it is, `after` once a button was pressed. */
  function mount(view: TasksView, after: TasksView = view, answer = 204, id = 'trickplay', ui = <TaskPage />) {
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
      <MemoryRouter initialEntries={[`/manage/processing/task/${id}`]}>
        <Routes>
          <Route path="/manage/processing/task/:id" element={ui} />
          <Route path="*" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    )
    return calls
  }
  const worker = (id: string, queue?: TaskQueue) => ({ id, running: Boolean(queue), done: 1, total: 4, queue })
  const buttons = () => screen.queryAllByRole('button', { name: /Запустить сейчас|Вернуть в расписание/ }).map((b) => b.textContent)

  it.each([
    [{ state: 'queued' }, ['Запустить сейчас'], 'В очереди'],
    [{ state: 'window', startsAt: '01:00' }, ['Запустить сейчас'], 'В\u00a001:00'],
    [{ state: 'playback' }, ['Запустить сейчас'], 'Пауза'],
    [{ state: 'running', urgent: true }, ['Вернуть в расписание'], 'Идёт'],
    [{ urgent: true }, ['Вернуть в расписание'], 'Идёт'],
    [{ state: 'running' }, [], 'Идёт'],
    [undefined, [], undefined],
  ] as [TaskQueue | undefined, string[], string | undefined][])('%o: the button %o, one status row', async (queue, names, status) => {
    mount({ workers: [worker('trickplay', queue)] })
    await screen.findByText('1 из 4')
    expect(buttons()).toEqual(names)
    const rows = screen.queryAllByText('Состояние').map((e) => e.closest('li')!.textContent)
    expect(rows).toEqual(status ? [`Состояние${status}`] : [])
  })

  it('«Запустить сейчас» posts, and the tasks are read again at once', async () => {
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
      <MemoryRouter initialEntries={['/manage/processing/task/trickplay']}>
        <Routes>
          <Route path="/manage/processing/task/:id" element={<TaskPage />} />
        </Routes>
      </MemoryRouter>,
    )
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    await user.click(await screen.findByRole('button', { name: 'Запустить сейчас' }))
    await waitFor(() => expect(calls).toEqual(['GET', 'POST', 'GET']))
    await act(() => vi.advanceTimersByTimeAsync(RUN_NOW_REREAD_MS))
    await waitFor(() => expect(screen.getByText('Состояние').closest('li')).toHaveTextContent('Идёт'))
    // once: the next read is the poll's
    await act(() => vi.advanceTimersByTimeAsync(RUN_NOW_REREAD_MS))
    expect(calls).toEqual(['GET', 'POST', 'GET', 'GET'])
  })

  it('«Вернуть в расписание» deletes, for the voice-overs too', async () => {
    const calls = mount(
      { vocleanQueue: { state: 'running', urgent: true }, workers: [] },
      { vocleanQueue: { state: 'queued' }, workers: [] },
      204,
      'x',
      <TaskRunGroup id="voclean" />,
    )
    await userEvent.click(await screen.findByRole('button', { name: 'Вернуть в расписание' }))
    expect(await screen.findByRole('button', { name: 'Запустить сейчас' }, { timeout: 2000 })).toBeEnabled()
    expect(calls).toContain('DELETE /api/admin/tasks/voclean/run')
  })

  it.each([
    ['task page', <TaskPage />],
    ['a group of its own', <TaskRunGroup id="trickplay" />],
  ])('%s: a refused press says why and the page goes on', async (_, ui) => {
    const v: TasksView = { workers: [worker('trickplay', { state: 'queued' })] }
    const calls = mount(v, v, 404, 'trickplay', ui)
    await userEvent.click(await screen.findByRole('button', { name: 'Запустить сейчас' }))
    expect(await screen.findByText('Задача не найдена')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Запустить сейчас' })).toBeEnabled())
    expect(calls.filter((c) => c.startsWith('GET'))).toHaveLength(2)
    // the next read keeps the reason on screen
    expect(screen.getByText('Задача не найдена')).toBeInTheDocument()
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

  it('says that a transcode slower than the film cannot keep up', async () => {
    show({ workers: [], running: [{ ...running[0]!, speed: 0.79 }] })
    const row = within((await screen.findByText('Сериал · С2, Э3')).closest('li')!)
    expect(row.getByText('Анна, iPhone · перекодирование 0,8×')).toBeInTheDocument()
    expect(row.getByText('Не успевает')).toHaveAttribute('data-tone', 'warning')
  })

  it('lists each piece of work with its title, details and bar, and a row opens its page', async () => {
    show({ workers: [], running })
    expect(await screen.findByRole('heading', { name: 'Сейчас' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Обработка медиатеки' })).toBeInTheDocument()
    const row = (label: string) => within(screen.getByText(label).closest('li')!)
    expect(row('Сериал · С2, Э3').getByText('Анна, iPhone · перекодирование 2,5×')).toBeInTheDocument()
    expect(row('Сериал · С2, Э3').getByRole('progressbar', { name: '«Сериал · С2, Э3»: просмотрено' })).toHaveAttribute('aria-valuenow', '27')
    expect(row(long).getByText('Папа, Safari, Mac')).toBeInTheDocument()
    expect(row('Дюна').getByText('Осталось ≈10 мин')).toBeInTheDocument()
    expect(row('Дюна').getByText(/^40\s%$/)).toBeInTheDocument()
    expect(row('Интерстеллар').getByText('В очереди')).toBeInTheDocument()
    expect(row('Интерстеллар').queryByRole('progressbar')).toBeNull()
    expect(row('Брат').getByText('Скачивание на устройство')).toBeInTheDocument()
    expect(row('Аватар').getByText('Осталось ≈25 мин')).toBeInTheDocument()
    expect(row('Сериал · С1, Э1').getByText('Очищенные озвучки')).toBeInTheDocument()
    expect(row('Дюна: Часть вторая').getByText('12 источников')).toBeInTheDocument()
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
    expect(within(li).getByText('Скачивание на устройство').className).toMatch(/clampTwo/)
  })

  it('says when nothing runs, and reads again every 5 s; every 2 s while something runs', async () => {
    const setInterval = vi.spyOn(window, 'setInterval')
    show({ workers: [], running: [] })
    expect(await screen.findByText('Ничего не выполняется')).toBeInTheDocument()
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
    expect(await screen.findByText('Ничего не выполняется')).toBeInTheDocument()
  })

  it('names the work in English too', () => {
    const tEn = (k: string, p?: Record<string, string | number>) => {
      let v = (en as Record<string, unknown>)[k] as string
      for (const [n, x] of Object.entries(p ?? {})) v = v.replace(`{${n}}`, String(x))
      return v
    }
    expect(tEn('tasks.now.none')).toBe('Nothing Running')
    expect(runningTitle(running[0]!, t)).toBe('Сериал · С2, Э3')
    expect(runningLine({ id: 's', kind: 'scan', title: '' }, t)).toBe('')
    expect(Object.keys(ru).filter((k) => k.startsWith('tasks.now.')).sort()).toEqual(Object.keys(en).filter((k) => k.startsWith('tasks.now.')).sort())
  })
})
