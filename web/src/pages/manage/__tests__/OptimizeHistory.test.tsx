// «История сжатия»: the jobs with before → after and the reason; «Вернуть
// оригинал» undoes and the list is read again; the server's refusals are said
// in words; «Удалить сохранённые оригиналы сейчас» asks first.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { OptimizeJob, OptimizeJobQuality, OptimizeSavings } from '../../../api/optimize'
import { t } from '../../../i18n'
import { jobLine, OptimizeHistory } from '../OptimizeHistory'
import { GB, job, json, SAVINGS_PATH, savings, stubFetch } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

// the default matching folds a no-break space into a plain one; the line keeps the one before «%»
const exact = { normalizer: (s: string) => s }

const totals = { freed: 5 * GB, pendingOriginals: 4 * GB, pendingSaving: 2 * GB, nextPurge: '2026-12-04T12:00:00Z', queued: 1 }

function mount(jobs: () => OptimizeJob[], onPost: (path: string) => Response = () => new Response(null, { status: 204 }), card: () => OptimizeSavings = () => savings()) {
  const calls = stubFetch((c) => {
    if (c.method === 'GET' && c.path === SAVINGS_PATH) return json(card())
    if (c.method === 'GET' && c.path.startsWith('/api/admin/optimize/jobs')) {
      const state = new URL(c.path, 'http://x').searchParams.get('state')
      return json({ jobs: jobs().filter((j) => !state || j.state === state), totals })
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

describe('jobLine', () => {
  it('ends with how well the picture was kept, for a job that was measured', () => {
    const line = jobLine(job({ quality: measured() }), t)
    expect(line).toMatch(/^4,0 ГБ → 2,0 ГБ · −50 % · Готово · /)
    expect(line).toMatch(/ · сходство 99,1\u00a0% · худшее 98,6\u00a0% на 29:10$/)
  })

  it('is as it was for a job without a measurement (an old one, music, audio only)', () => {
    expect(jobLine(job(), t)).not.toMatch(/сходство/)
    expect(jobLine(job({ quality: undefined }), t)).toBe(jobLine(job(), t))
  })

  it('shows it for a reverted job, whose result was measured, and for one left alone on the quality check', () => {
    expect(jobLine(job({ state: 'reverted', canRevert: false, origUntil: null, quality: measured() }), t)).toMatch(/Оригинал возвращён · .*сходство 99,1\u00a0% · худшее 98,6\u00a0% на 29:10$/)
    const failed = jobLine(over({ state: 'failed', reason: 'quality', quality: measured({ ssim: 0.975, worstSsim: 0.961, worstAtMs: 3_725_000 }) }), t)
    expect(failed).toMatch(/Не удалось · Результат хуже порога качества · .*сходство 97,5\u00a0% · худшее 96,1\u00a0% на 1:02:05$/)
    // the worker ends it as a remembered skip now; a failed one is from before
    const skipped = jobLine(over({ state: 'skipped', reason: 'quality', quality: measured({ ssim: 0.975, worstSsim: 0.961, worstAtMs: 3_725_000 }) }), t)
    expect(skipped).toMatch(/Пропущено · Результат хуже порога качества · .*сходство 97,5\u00a0% · худшее 96,1\u00a0% на 1:02:05$/)
  })

  it('shows nothing where the figures are the probes’s and describe no result', () => {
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
    for (const c of cases) expect(jobLine(over(c), t), JSON.stringify(c)).not.toMatch(/сходство/)
  })
})

describe('«История сжатия»', () => {
  it('shows the likeness in the row of a measured job, and nothing new in the others', async () => {
    mount(() => [job({ quality: measured() }), job({ id: 2, title: 'Брат' })])
    expect(await screen.findByText(/сходство 99,1\u00a0% · худшее 98,6\u00a0% на 29:10/, exact)).toBeInTheDocument()
    expect(screen.getAllByText(/сходство/, exact)).toHaveLength(1)
  })

  it('lists the jobs with sizes, state and reason, and the totals', async () => {
    mount(() => [
      job(),
      job({ id: 2, title: 'Брат', state: 'skipped', reason: 'dolby_vision', sizeAfter: 0, estAfter: 0, canRevert: false, origUntil: null }),
      job({ id: 3, title: 'Вий', state: 'failed', reason: 'verify', sizeAfter: 0, canRevert: false, origUntil: null, error: 'ffmpeg: exit 1' }),
      job({ id: 4, title: 'Сёгун', state: 'queued', sizeAfter: 0, canRevert: false, origUntil: null, finishedAt: null }),
    ])
    expect(await screen.findByText('Дюна')).toBeInTheDocument()
    expect(screen.getByText(/4,0 ГБ → 2,0 ГБ · −50 % · Готово/)).toBeInTheDocument()
    expect(screen.getByText(/Пропущено · Dolby Vision не трогаем/)).toBeInTheDocument()
    // the error is under the line, cut to two lines (ui/ClampedText), not in it
    expect(screen.getByText(/Не удалось · Результат не прошёл проверку · /)).toBeInTheDocument()
    expect(screen.getByText('ffmpeg: exit 1')).toBeInTheDocument()
    // what was freed is the card over the list, not a grey line
    const card = await screen.findByTestId('optimize-savings')
    expect(within(card).getByRole('heading', { name: 'Сжатие сэкономило 5,0 ГБ' })).toBeInTheDocument()
    expect(within(card).getByText('+ 2,0 ГБ освободится 4 декабря')).toBeInTheDocument()
    expect(screen.queryByTestId('optimize-totals')).toBeNull()
    // the buttons fit the state
    expect(screen.getAllByRole('button', { name: 'Вернуть оригинал' })).toHaveLength(1)
    expect(screen.getAllByRole('button', { name: 'Повторить' })).toHaveLength(2)
    expect(screen.getAllByRole('button', { name: 'Отменить' })).toHaveLength(1)
  })

  it('the failed jobs stand over the history in a group of their own, «Повторить все» queues each again', async () => {
    let retried: string[] = []
    const calls = mount(
      () => [
        job(),
        job({ id: 3, title: 'Вий', state: retried.includes('3') ? 'queued' : 'failed', reason: 'verify', sizeAfter: 0, canRevert: false, origUntil: null }),
        job({ id: 5, title: 'Морозко', state: 'failed', reason: 'ffmpeg', sizeAfter: 0, canRevert: false, origUntil: null }),
        // a verdict on the file, not a breakage: in the history with its detail, never in the group nor «Повторить все»
        job({
          id: 6,
          title: 'Боба',
          state: 'skipped',
          reason: 'scene_over_source',
          sizeAfter: 0,
          canRevert: false,
          origUntil: null,
          error: '1 stretches of 30 s are bigger than the source',
        }),
      ],
      (path) => {
        const id = path.match(/jobs\/(\d+)\/retry/)?.[1]
        if (id === '5') return json({ error: 'not_retryable' }, 409)
        if (id) retried = [...retried, id]
        return new Response(null, { status: 204 })
      },
    )
    const group = (await screen.findByRole('heading', { name: 'Не удалось · 2' })).closest('section')!
    expect(within(group).getByText('Вий')).toBeInTheDocument()
    expect(within(group).getByText('Морозко')).toBeInTheDocument()
    // a failed job is not listed twice
    expect(screen.getAllByText('Вий')).toHaveLength(1)
    expect(within(group).queryByText('Боба')).toBeNull()
    expect(screen.getByText(/Пропущено · Сцена результата больше исходной/)).toBeInTheDocument()
    expect(screen.getByText('1 stretches of 30 s are bigger than the source')).toBeInTheDocument()
    // the group comes before the history
    const history = screen.getByText('Дюна').closest('section')!
    expect(group.compareDocumentPosition(history) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    await userEvent.click(within(group).getByRole('button', { name: 'Повторить все' }))
    await waitFor(() => expect(calls.filter((c) => c.method === 'POST' && /\/retry$/.test(c.path)).map((c) => c.path)).toEqual(['/api/admin/optimize/jobs/3/retry', '/api/admin/optimize/jobs/5/retry']))
    expect(await screen.findByText('Снова в очереди: 1 задача')).toBeInTheDocument()
    expect(await screen.findByRole('heading', { name: 'Не удалось · 1' })).toBeInTheDocument()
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
    await userEvent.click(await screen.findByRole('button', { name: 'Вернуть оригинал' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/admin/optimize/jobs/1/revert')).toBe(true))
    expect(await screen.findByText(/Оригинал возвращён/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Вернуть оригинал' })).toBeNull()
  })

  it('a revert reads the card again with the list: the saving that went back is gone from it', async () => {
    let reverted = false
    const calls = mount(
      () => [job({ state: reverted ? 'reverted' : 'done', canRevert: !reverted })],
      (path) => {
        if (path.endsWith('/jobs/1/revert')) reverted = true
        return new Response(null, { status: 204 })
      },
      () => (reverted ? savings({ disks: [], saved: 0, pending: 0, pendingDate: null, pendingLastDate: null, files: 0, savedLast30Days: 0 }) : savings()),
    )
    expect(await screen.findByRole('heading', { name: 'Сжатие сэкономило 5,0 ГБ' })).toBeInTheDocument()
    const before = calls.filter((c) => c.path === SAVINGS_PATH).length
    await userEvent.click(await screen.findByRole('button', { name: 'Вернуть оригинал' }))
    expect(await screen.findByRole('heading', { name: 'Пока ничего не сжато' })).toBeInTheDocument()
    expect(calls.filter((c) => c.path === SAVINGS_PATH).length).toBeGreaterThan(before)
  })

  it('deleting the kept originals reads the card again: what was pending is saved', async () => {
    let purged = false
    mount(
      () => [job()],
      (path) => {
        if (path.endsWith('/originals/delete')) purged = true
        return path.endsWith('/originals/delete') ? json({ freed: 2 * GB }) : new Response(null, { status: 204 })
      },
      () => (purged ? savings({ saved: 7 * GB, pending: 0, pendingDate: null, pendingLastDate: null }) : savings()),
    )
    expect(await screen.findByText('+ 2,0 ГБ освободится 4 декабря')).toBeInTheDocument()
    await userEvent.click(await screen.findByRole('button', { name: 'Удалить сохранённые оригиналы сейчас' }))
    await userEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Удалить' }))
    expect(await screen.findByRole('heading', { name: 'Сжатие сэкономило 7,0 ГБ' })).toBeInTheDocument()
    expect(screen.queryByText(/освободится/)).toBeNull()
  })

  it('a job whose file was queued again offers no retry', async () => {
    mount(() => [job({ id: 9, state: 'skipped', canRevert: false, superseded: true }), job({ id: 10, state: 'queued', canRevert: false })])
    expect(await screen.findByRole('button', { name: 'Отменить' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Повторить' })).toBeNull()
  })

  it('retry and cancel post to their job', async () => {
    const calls = mount(() => [job({ id: 7, state: 'failed', canRevert: false }), job({ id: 8, state: 'queued', canRevert: false })])
    await userEvent.click(await screen.findByRole('button', { name: 'Повторить' }))
    await waitFor(() => expect(calls.some((c) => c.path === '/api/admin/optimize/jobs/7/retry')).toBe(true))
    await userEvent.click(await screen.findByRole('button', { name: 'Отменить' }))
    await waitFor(() => expect(calls.some((c) => c.path === '/api/admin/optimize/jobs/8/cancel')).toBe(true))
  })

  it('a refusal is said in words', async () => {
    mount(
      () => [job()],
      () => json({ error: 'original_gone' }, 409),
    )
    await userEvent.click(await screen.findByRole('button', { name: 'Вернуть оригинал' }))
    expect(await screen.findByText('Оригинал уже удалён')).toBeInTheDocument()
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

  it('the page\'s two actions are rows of a group, not capsules over the page', async () => {
    mount(() => [job()])
    const link = await screen.findByRole('link', { name: 'Предложения для сжатия' })
    expect(link).toHaveAttribute('href', '/manage/optimize/suggestions')
    const purge = screen.getByRole('button', { name: 'Удалить сохранённые оригиналы сейчас' })
    // both in one list, the way iOS Settings draws a screen's actions
    expect(link.closest('ul')).toBe(purge.closest('ul'))
  })

  it('an empty history says so', async () => {
    mount(() => [])
    expect(await screen.findByText('Пока ничего не сжималось.')).toBeInTheDocument()
  })
})
