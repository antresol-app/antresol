// «Очищенные озвучки»: what is being cleaned with its bar and what is left,
// what waits in order, a pause for a viewer, the empty line.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { RunningJob, VocleanLine } from '../../../api/types'
import { VocleanQueue } from '../VocleanQueue'

const job = (episode: number, patch: Partial<RunningJob> = {}): RunningJob => ({ id: `voclean:${episode}:model`, kind: 'voclean', title: 'Тьма', season: 1, episode, mode: 'model', ...patch })

function show(line: VocleanLine) {
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(line), { status: 200, headers: { 'Content-Type': 'application/json' } })))
  render(
    <MemoryRouter initialEntries={['/manage/processing/voclean']}>
      <VocleanQueue />
    </MemoryRouter>,
  )
}

afterEach(() => vi.unstubAllGlobals())

describe('the cleaning’s queue', () => {
  it('shows the file being cleaned with its bar and those after it in order', async () => {
    show({ now: job(3, { percent: 41.7, etaSec: 1500, subtitle: 'Тайны' }), queue: [job(4), job(5, { mode: 'clean' })], more: 7 })
    expect(await screen.findByText('Тьма · С1, Э3')).toBeInTheDocument()
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '41')
    expect(screen.getByText(/^41\s%$/)).toBeInTheDocument()
    expect(screen.getByText(/^Осталось ≈25\sмин$/)).toBeInTheDocument()
    const next = screen.getByRole('region', { name: 'Далее (9)' })
    expect(within(next).getAllByText(/^Тьма · /).map((e) => e.textContent)).toEqual(['Тьма · С1, Э4', 'Тьма · С1, Э5'])
    expect(within(next).getByText('и ещё 7')).toBeInTheDocument()
  })

  it('says a pause for a viewer', async () => {
    show({ now: job(3, { percent: 10, state: 'held' }), queue: [] })
    expect(await screen.findByText('Пауза: идёт просмотр')).toBeInTheDocument()
    expect(screen.getByText('Очередь пуста')).toBeInTheDocument()
  })

  it('says when nothing is cleaned', async () => {
    show({ queue: [] })
    expect(await screen.findByText('Ничего не выполняется')).toBeInTheDocument()
    expect(screen.queryByRole('progressbar')).toBeNull()
  })

  it('has «Запустить сейчас» while the cleaning waits, and posts it', async () => {
    const calls: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? 'GET'
        calls.push(`${method} ${String(input)}`)
        if (method !== 'GET') return new Response(null, { status: 204 })
        const body = String(input).endsWith('/tasks') ? { workers: [], vocleanQueue: { state: 'window', startsAt: '01:00' } } : { queue: [] }
        return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }),
    )
    render(
      <MemoryRouter>
        <VocleanQueue />
      </MemoryRouter>,
    )
    await userEvent.click(await screen.findByRole('button', { name: 'Запустить сейчас' }))
    expect(calls).toContain('POST /api/admin/tasks/voclean/run')
  })

  it('«Проверить сейчас» asks the server to look for new voice-overs and says when it has', async () => {
    const calls: string[] = []
    let looked = false
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const call = `${init?.method ?? 'GET'} ${String(input)}`
        calls.push(call)
        if (call === 'POST /api/admin/voclean/check') {
          looked = true
          return new Response(JSON.stringify({ after: 1000 }), { status: 202, headers: { 'Content-Type': 'application/json' } })
        }
        const body = String(input).endsWith('/tasks') ? { workers: [] } : { queue: [], ...(looked ? { checkedAt: 2000 } : {}) }
        return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }),
    )
    render(
      <MemoryRouter>
        <VocleanQueue />
      </MemoryRouter>,
    )
    await userEvent.click(await screen.findByRole('button', { name: 'Проверить сейчас' }))
    expect(calls).toContain('POST /api/admin/voclean/check')
    expect(await screen.findByText(/^Проверено в \d\d:\d\d$/, {}, { timeout: 4000 })).toBeInTheDocument()
  })

  it('has no «Проверить сейчас» while a file is being cleaned', async () => {
    show({ now: job(3, { percent: 10 }), queue: [] })
    await screen.findByText('Тьма · С1, Э3')
    expect(screen.queryByRole('button', { name: 'Проверить сейчас' })).toBeNull()
  })
})
