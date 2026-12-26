// «История сжатия»: the jobs that are over with what each saved and their
// state's ring, filtered by how they ended, a short list first; a row opens the
// job's sheet with the sizes, the reason and the likeness, where «Вернуть
// оригинал» undoes and «Повторить» queues again (the list is read again); the
// server's refusals are said in words; «Удалить сохранённые оригиналы сейчас»
// asks first.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { OptimizeJob, OptimizeJobQuality } from '../../../api/optimize'
import { t } from '../../../i18n'
import { jobFacts, jobValue, OptimizeHistory } from '../OptimizeHistory'
import { GB, job, json, SAVINGS_PATH, savings, stubFetch } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

// the default matching folds a no-break space into a plain one; the likeness keeps the one before «%»
const exact = { normalizer: (s: string) => s }

const totals = { freed: 5 * GB, pendingOriginals: 4 * GB, pendingSaving: 2 * GB, nextPurge: '2026-12-04T12:00:00Z', queued: 1 }

const OVER = ['done', 'failed', 'skipped', 'reverted', 'cancelled']

/** The history's server: state=over the jobs that ended (with how many ended each way), state=<s> those in it, a page of `limit`. */
function mount(jobs: () => OptimizeJob[], onPost: (path: string) => Response = () => new Response(null, { status: 204 })) {
  const calls = stubFetch((c) => {
    if (c.method === 'GET' && c.path === SAVINGS_PATH) return json(savings())
    if (c.method === 'GET' && c.path.startsWith('/api/admin/optimize/jobs')) {
      const q = new URL(c.path, 'http://x').searchParams
      const state = q.get('state')
      const limit = Number(q.get('limit') ?? 100)
      const all = jobs()
      const picked = all.filter((j) => (state === 'over' ? OVER.includes(j.state) : !state || j.state === state))
      const counts = Object.fromEntries(OVER.map((st) => [st, all.filter((j) => j.state === st).length]))
      return json({ jobs: picked.slice(0, limit), totals, ...(state === 'over' ? { counts } : {}) })
    }
    if (c.method === 'POST') return onPost(c.path)
    return undefined
  })
  render(
    <MemoryRouter>
      <OptimizeHistory />
    </MemoryRouter>,
  )
  return calls
}

const measured = (patch: Partial<OptimizeJobQuality> = {}): OptimizeJobQuality => ({
  tier: 'balanced', mode: 'icq', value: 24, ssim: 0.9913, worstSsim: 0.9861, worstAtMs: 1_750_000, worstP5: 0.97, worstLift: 0.96, xpsnr: 41.5, vmaf: 95.2, windows: 5, ...patch,
})
/** a job that is over without a result: no kept original, nothing after */
const over = (patch: Partial<OptimizeJob>): OptimizeJob => job({ sizeAfter: 0, canRevert: false, origUntil: null, quality: measured(), ...patch })

const fact = (j: OptimizeJob, label: string) => jobFacts(j, t).find((f) => f.label === label)?.value
const likeness = (j: OptimizeJob) => fact(j, 'Качество')

describe('jobValue', () => {
  it('is what a compressed file saved, nothing for the others', () => {
    expect(jobValue(job(), t)).toMatch(/^−50\s%$/)
    expect(jobValue(job({ state: 'reverted' }), t)).toBe('')
    expect(jobValue(over({ state: 'skipped' }), t)).toBe('')
    expect(jobValue(job({ sizeAfter: 4 * GB }), t)).toBe('')
  })
})

describe('jobFacts', () => {
  it('has how it ended, the sizes, when, and until when the original is kept', () => {
    expect(jobFacts(job(), t).map((f) => f.label)).toEqual(['Состояние', 'Размер', 'Закончено', 'Оригинал хранится до'])
    expect(fact(job(), 'Состояние')).toBe('Готово')
    expect(fact(job(), 'Размер')).toBe('4,0 ГБ → 2,0 ГБ')
    expect(fact(job(), 'Оригинал хранится до')).toBe('4 декабря')
    expect(fact(job({ canRevert: false }), 'Оригинал хранится до')).toBeUndefined()
    // not done: the size alone, no estimate that would read as the result
    expect(fact(over({ state: 'skipped' }), 'Размер')).toBe('4,0 ГБ')
    expect(fact(over({ state: 'skipped', estAfter: 0 }), 'Размер')).toBe('4,0 ГБ')
    expect(fact(over({ state: 'failed', sizeBefore: 0 }), 'Размер')).toBeUndefined()
  })

  it('says how well the picture was kept, for a job that was measured', () => {
    expect(likeness(job({ quality: measured() }))).toBe('99,1\u00a0%')
    expect(fact(job({ quality: measured() }), 'Худшая сцена')).toBe('98,6\u00a0% на 29:10')
    // an old one, music, audio only
    expect(likeness(job())).toBeUndefined()
    expect(likeness(job({ quality: undefined }))).toBeUndefined()
  })

  it('says it for a reverted job, whose result was measured, and for one left alone on the quality check', () => {
    expect(likeness(job({ state: 'reverted', canRevert: false, origUntil: null, quality: measured() }))).toBe('99,1\u00a0%')
    // the worker ends it as a remembered skip now; a failed one is from before
    for (const state of ['failed', 'skipped'] as const) {
      const j = over({ state, reason: 'quality', quality: measured({ ssim: 0.975, worstSsim: 0.961, worstAtMs: 3_725_000 }) })
      expect(likeness(j), state).toBe('97,5\u00a0%')
      expect(fact(j, 'Худшая сцена'), state).toBe('96,1\u00a0% на 1:02:05')
    }
  })

  it('says nothing where the figures are the probes’s and describe no result', () => {
    const open = { finishedAt: null }
    const cases: Partial<OptimizeJob>[] = [
      { state: 'queued', ...open },
      { state: 'running', ...open },
      { state: 'swapping', ...open },
      { state: 'cancelled' },
      { state: 'failed', reason: 'ffmpeg' },
      { state: 'failed', reason: 'verify' },
      { state: 'failed', reason: 'scene_over_source' },
      { state: 'failed' },
      { state: 'skipped', reason: 'quality_unreachable' },
      { state: 'skipped', reason: 'not_worth' },
      { state: 'skipped', reason: 'not_worth_probed' },
      { state: 'skipped', reason: 'scene_over_source' },
    ]
    for (const c of cases) expect(likeness(over(c)), JSON.stringify(c)).toBeUndefined()
  })
})

/** The sheet of the job with this title, opened from its row. */
async function open(title = 'Дюна') {
  await userEvent.click(await screen.findByRole('button', { name: new RegExp(title) }))
  return screen.findByRole('dialog', { name: title })
}

describe('«История сжатия»', () => {
  it('a row says what was saved; its sheet has the facts and the likeness, and closes back', async () => {
    mount(() => [job({ quality: measured() }), job({ id: 2, title: 'Брат' })])
    const row = await screen.findByRole('button', { name: /Дюна/ })
    expect(row).toHaveTextContent(/−50\s%/)
    expect(screen.queryByText('Качество')).toBeNull()
    const sheet = await open()
    expect(within(sheet).getByText('4,0 ГБ → 2,0 ГБ')).toBeInTheDocument()
    expect(within(sheet).getByText('98,6\u00a0% на 29:10', exact)).toBeInTheDocument()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Закрыть' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('an episode is named with its show, in the list and in its sheet', async () => {
    mount(() => [job({ title: 'Серия 9', show: 'Сёгун', season: 1, episode: 9 })])
    const sheet = await open('Сёгун · С1, Э9 · Серия 9')
    expect(within(sheet).getByText('Готово')).toBeInTheDocument()
  })

  it('lists the jobs that are over, the compressed, skipped and failed alike, each with its state’s ring; not the queue', async () => {
    const calls = mount(() => [
      job(),
      job({ id: 2, title: 'Брат', state: 'skipped', reason: 'dolby_vision', sizeAfter: 0, estAfter: 0, canRevert: false, origUntil: null }),
      job({ id: 3, title: 'Вий', state: 'failed', reason: 'verify', sizeAfter: 0, canRevert: false, origUntil: null, error: 'ffmpeg: exit 1' }),
      job({ id: 4, title: 'Сёгун', state: 'queued', sizeAfter: 0, canRevert: false, origUntil: null, finishedAt: null }),
    ])
    expect(await screen.findByText('Дюна')).toBeInTheDocument()
    expect(calls.some((c) => c.method === 'GET' && /state=over/.test(c.path))).toBe(true)
    // what is queued is the compression page's queue
    expect(screen.queryByText('Сёгун')).toBeNull()
    expect(screen.getByRole('heading', { name: 'Последние · 3' })).toBeInTheDocument()
    // the state's colour: green for compressed, red for failed, grey for skipped
    const ring = (title: string) => screen.getByText(title).closest('li')!.querySelector('[data-state]')?.getAttribute('data-state')
    expect([ring('Дюна'), ring('Вий'), ring('Брат')]).toEqual(['done', 'bad', 'off'])
    // the buttons are in the sheet, and fit the state
    expect(screen.queryByRole('button', { name: /Вернуть оригинал|Повторить/ })).toBeNull()
    for (const [title, has, hasNot] of [['Дюна', 'Вернуть оригинал', 'Повторить'], ['Брат', 'Повторить', 'Вернуть оригинал'], ['Вий', 'Повторить', 'Вернуть оригинал']] as const) {
      const sheet = await open(title)
      expect(within(sheet).getByRole('button', { name: has }), title).toBeInTheDocument()
      expect(within(sheet).queryByRole('button', { name: hasNot }), title).toBeNull()
      // why it was left alone, and ffmpeg's own words
      if (title === 'Брат') expect(within(sheet).getByText('Dolby Vision не трогаем')).toBeInTheDocument()
      if (title === 'Вий') {
        expect(sheet).toHaveTextContent('Результат не прошёл проверку')
        // behind «Подробнее», in a sheet of its own
        expect(within(sheet).queryByText('ffmpeg: exit 1')).toBeNull()
        await userEvent.click(within(sheet).getByRole('button', { name: 'Подробнее' }))
        const text = await screen.findByText('ffmpeg: exit 1')
        await userEvent.click(within(text.closest<HTMLElement>('[role="dialog"]')!).getByRole('button', { name: 'Готово' }))
        await waitFor(() => expect(screen.queryByText('ffmpeg: exit 1')).toBeNull())
      }
      await userEvent.click(within(sheet).getByRole('button', { name: 'Закрыть' }))
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    }
  })

  it('the segmented control shows one way of ending; «Ошибки» has «Повторить все», which queues each again', async () => {
    let retried: string[] = []
    const calls = mount(
      () => [
        job(),
        job({ id: 3, title: 'Вий', state: retried.includes('3') ? 'queued' : 'failed', reason: 'verify', sizeAfter: 0, canRevert: false, origUntil: null }),
        job({ id: 5, title: 'Морозко', state: 'failed', reason: 'ffmpeg', sizeAfter: 0, canRevert: false, origUntil: null }),
        job({ id: 6, title: 'Боба', state: 'skipped', reason: 'scene_over_source', sizeAfter: 0, canRevert: false, origUntil: null }),
      ],
      (path) => {
        const id = path.match(/jobs\/(\d+)\/retry/)?.[1]
        if (id === '5') return json({ error: 'not_retryable' }, 409)
        if (id) retried = [...retried, id]
        return new Response(null, { status: 204 })
      },
    )
    expect(await screen.findByText('Боба')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('radio', { name: 'Ошибки' }))
    const group = (await screen.findByRole('heading', { name: 'Не удалось · 2' })).closest('section')!
    expect(within(group).getByText('Вий')).toBeInTheDocument()
    expect(within(group).getByText('Морозко')).toBeInTheDocument()
    expect(screen.queryByText('Боба')).toBeNull()
    expect(screen.queryByText('Дюна')).toBeNull()
    expect(calls.some((c) => c.method === 'GET' && /state=failed/.test(c.path))).toBe(true)
    await userEvent.click(within(group).getByRole('button', { name: 'Повторить все' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'POST' && /\/retry$/.test(c.path)).map((c) => c.path)).toEqual(['/api/admin/optimize/jobs/3/retry', '/api/admin/optimize/jobs/5/retry']))
    expect(await screen.findByText('Снова в очереди: 1 задача')).toBeInTheDocument()
    expect(await screen.findByRole('heading', { name: 'Не удалось · 1' })).toBeInTheDocument()
    // «Сжаты»: the compressed alone, and no «Повторить все»
    await userEvent.click(screen.getByRole('radio', { name: 'Сжаты' }))
    expect(await screen.findByRole('heading', { name: 'Сжаты · 1' })).toBeInTheDocument()
    expect(screen.getByText('Дюна')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Повторить все' })).toBeNull()
  })

  it('a short list at first, the rest behind «Показать все»', async () => {
    const calls = mount(() => Array.from({ length: 12 }, (_, i) => job({ id: i + 1, title: `Фильм ${i + 1}` })))
    expect(await screen.findByText('Фильм 10')).toBeInTheDocument()
    expect(screen.queryByText('Фильм 11')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Показать все (12)' }))
    expect(await screen.findByText('Фильм 12')).toBeInTheDocument()
    expect(calls.some((c) => c.method === 'GET' && /state=over/.test(c.path) && /limit=100/.test(c.path))).toBe(true)
    expect(screen.queryByRole('button', { name: /Показать все/ })).toBeNull()
  })

  it('«Вернуть оригинал» posts the revert and reads the list again', async () => {
    let reverted = false
    const calls = mount(
      () => [job({ state: reverted ? 'reverted' : 'done', canRevert: !reverted })],
      (path) => {
        if (path.endsWith('/jobs/1/revert')) reverted = true
        return new Response(null, { status: 204 })
      },
    )
    await userEvent.click(within(await open()).getByRole('button', { name: 'Вернуть оригинал' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/admin/optimize/jobs/1/revert')).toBe(true))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const reads = calls.slice(calls.findIndex((c) => c.method === 'POST')).filter((c) => c.method === 'GET')
    expect(reads.length).toBeGreaterThan(0)
    const sheet = await open()
    expect(within(sheet).getByText('Оригинал возвращён')).toBeInTheDocument()
    expect(within(sheet).queryByRole('button', { name: 'Вернуть оригинал' })).toBeNull()
  })

  it('a job whose file was queued again offers no retry', async () => {
    mount(() => [job({ id: 9, state: 'skipped', canRevert: false, superseded: true })])
    const sheet = await open()
    expect(within(sheet).getByText('Пропущено')).toBeInTheDocument()
    expect(within(sheet).queryByRole('button', { name: 'Повторить' })).toBeNull()
  })

  it('retry posts to its job', async () => {
    const calls = mount(() => [job({ id: 7, state: 'failed', canRevert: false })])
    await userEvent.click(within(await open()).getByRole('button', { name: 'Повторить' }))
    await waitFor(() => expect(calls.some((c) => c.path === '/api/admin/optimize/jobs/7/retry')).toBe(true))
  })

  it('a refusal is said in words', async () => {
    mount(
      () => [job()],
      () => json({ error: 'original_gone' }, 409),
    )
    await userEvent.click(within(await open()).getByRole('button', { name: 'Вернуть оригинал' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Оригинал уже удалён')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('«Удалить сохранённые оригиналы сейчас» asks first, then deletes', async () => {
    const calls = mount(
      () => [job()],
      (path) => (path.endsWith('/originals/delete') ? json({ freed: 4 * GB }) : new Response(null, { status: 204 })),
    )
    await userEvent.click(await screen.findByRole('button', { name: 'Удалить сохранённые оригиналы сейчас' }))
    const sheet = await screen.findByRole('alertdialog', { name: 'Удалить сохранённые оригиналы?' })
    expect(within(sheet).getByText('Освободится 4,0 ГБ. Вернуть оригиналы после этого будет нельзя.')).toBeInTheDocument()
    expect(calls.some((c) => c.path.endsWith('/originals/delete'))).toBe(false)
    await userEvent.click(within(sheet).getByRole('button', { name: 'Удалить' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/admin/optimize/originals/delete')).toBe(true))
    expect(await screen.findByText('Оригиналы удалены, освобождено 4,0 ГБ')).toBeInTheDocument()
  })

  it('the destructive action is a row of a group, and the way back leads to the compression page', async () => {
    mount(() => [job()])
    const purge = await screen.findByRole('button', { name: 'Удалить сохранённые оригиналы сейчас' })
    expect(purge.closest('ul')).not.toBeNull()
    expect(screen.getByRole('link', { name: 'Сжатие' })).toHaveAttribute('href', '/manage/processing/compression')
  })

  it('an empty history says so', async () => {
    mount(() => [])
    expect(await screen.findByText('Пока ничего не сжималось.')).toBeInTheDocument()
  })
})
