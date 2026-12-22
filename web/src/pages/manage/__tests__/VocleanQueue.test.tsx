// «Очищенные озвучки»: what is being cleaned with its bar and what is left,
// what waits in order, a pause for a viewer, the empty line.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import type { RunningJob, VocleanLine } from '../../../api/types'
import en from '../../../i18n/en/manageLibrary'
import ru from '../../../i18n/ru/manageLibrary'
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
    expect(screen.getByText(/^Локальная аудиомодель · осталось ≈25\sмин · «Тайны»$/)).toBeInTheDocument()
    const next = screen.getByRole('region', { name: 'Далее (9)' })
    expect(within(next).getAllByText(/^Тьма · /).map((e) => e.textContent)).toEqual(['Тьма · С1, Э4', 'Тьма · С1, Э5'])
    expect(within(next).getByText('и ещё 7')).toBeInTheDocument()
  })

  it('says a pause for a viewer', async () => {
    show({ now: job(3, { percent: 10, state: 'held' }), queue: [] })
    expect(await screen.findByText('Локальная аудиомодель · пауза: идёт просмотр')).toBeInTheDocument()
    expect(screen.getByText('Очередь пуста')).toBeInTheDocument()
  })

  it('says when nothing is cleaned', async () => {
    show({ queue: [] })
    expect(await screen.findByText('Сейчас ничего не выполняется')).toBeInTheDocument()
    expect(screen.queryByRole('progressbar')).toBeNull()
  })

  it('has its words in both languages', () => {
    for (const w of ['clean', 'model', 'language']) for (const d of [en, ru] as Record<string, unknown>[]) expect(d[`tasks.voclean.work.${w}`]).toBeTruthy()
  })
})
