// One task's page (/manage/processing/task/:id): how much is done, what it is
// on, the last run, what is wrong, the way to its settings; the scan's with
// what the library held. «Запустить сейчас» is in Tasks.test.tsx.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { LibraryStatus, TaskProgress, TasksView } from '../../../api/types'
import { TaskPage } from '../TaskPage'

function Where() {
  return <span data-testid="where">{useLocation().pathname}</span>
}

function mount(id: string, view: TasksView, status = 200) {
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(status === 200 ? view : { error: 'Нет связи' }), { status, headers: { 'Content-Type': 'application/json' } })))
  render(
    <MemoryRouter initialEntries={[`/manage/processing/task/${id}`]}>
      <Routes>
        <Route path="/manage/processing/task/:id" element={<TaskPage />} />
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  )
}

const worker = (patch: Partial<TaskProgress>): TaskProgress => ({ id: 'transcripts', running: false, done: 2, total: 12, ...patch })
const scan = (patch: Partial<LibraryStatus> = {}): LibraryStatus => ({
  running: false, queued: false, movies: 1200, episodes: 30, albums: 0, tracks: 0, books: 4, audiobooks: 0, comics: 0, files: 0, skipped: 0, removed: 0, ...patch,
})
const row = (label: string) => screen.getByText(label).closest('li')!

afterEach(() => vi.unstubAllGlobals())

describe('a task’s page', () => {
  it('has the counts, what it is on and the way back; no «Последний запуск» while a first run goes', async () => {
    mount('transcripts', { workers: [worker({ running: true, now: 'Старик и море', nowPercent: 40 })] })
    expect(await screen.findByRole('heading', { level: 2, name: 'Расшифровки аудиокниг' })).toBeInTheDocument()
    expect(row('Готово')).toHaveTextContent('2 из 12')
    expect(screen.getByRole('progressbar', { name: 'Готово' })).toBeInTheDocument()
    expect(row('Старик и море')).toHaveTextContent(/40\s%/)
    expect(row('Состояние')).toHaveTextContent('Идёт')
    expect(screen.queryByText('Последний запуск')).toBeNull()
    expect(screen.getByRole('link', { name: 'Обработка медиатеки' })).toHaveAttribute('href', '/manage/processing')
  })

  it('says why it stands, with the error and the last run, and opens its settings', async () => {
    mount('transcripts', { workers: [worker({ state: 'waiting', error: 'stt: 429 Too Many Requests', lastRun: new Date().toISOString() })] })
    await screen.findByText('Состояние')
    expect(row('Состояние')).toHaveTextContent('Сервис не отвечает')
    expect(row('Состояние')).toHaveTextContent('stt: 429 Too Many Requests')
    expect(row('Последний запуск')).not.toHaveTextContent('Не запускалась')
    expect(screen.queryByRole('progressbar')).toBeNull()
    await userEvent.click(screen.getByRole('link', { name: 'Настройки' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/settings/ai')
  })

  it('a worker that never ran says so; one without settings has no link to them', async () => {
    mount('loudness', { workers: [worker({ id: 'loudness', done: 0, total: 0 })] })
    await screen.findByText('Последний запуск')
    expect(row('Последний запуск')).toHaveTextContent('Не запускалась')
    expect(screen.queryByText('Готово')).toBeNull()
    expect(screen.queryByText('Состояние')).toBeNull()
    expect(screen.queryByRole('link', { name: 'Настройки' })).toBeNull()
  })

  it('the scan: the last one with what the library held, zeroes left out', async () => {
    mount('scan', { scan: scan({ finishedAt: new Date().toISOString() }), workers: [] })
    await screen.findByText('Фильмы')
    expect(row('Фильмы')).toHaveTextContent('1 200')
    expect(row('Серии')).toHaveTextContent('30')
    expect(row('Книги')).toHaveTextContent('4')
    expect(screen.queryByText('Альбомы')).toBeNull()
    expect(screen.queryByText('Состояние')).toBeNull()
  })

  it('the scan that failed says what failed; one that never ran says that', async () => {
    mount('scan', { scan: scan({ error: 'permission denied' }), workers: [] })
    await screen.findByText('Состояние')
    expect(row('Состояние')).toHaveTextContent('Ошибка')
    expect(row('Состояние')).toHaveTextContent('permission denied')
  })

  it('a never scanned library', async () => {
    mount('scan', { scan: scan(), workers: [] })
    await screen.findByText('Последний запуск')
    expect(row('Последний запуск')).toHaveTextContent('Не запускалась')
    expect(screen.queryByText('Фильмы')).toBeNull()
  })

  it('an unknown id goes back to the list', async () => {
    mount('nope', { workers: [] })
    expect(await screen.findByTestId('where')).toHaveTextContent(/^\/manage\/processing$/)
  })

  it.each([
    ['optimize', '/manage/processing/compression'],
    ['voclean', '/manage/processing/voclean'],
  ])('%s has a page of its own', async (id, to) => {
    mount(id, { workers: [] })
    expect(await screen.findByTestId('where')).toHaveTextContent(to)
  })

  it('says it when the tasks could not be read', async () => {
    mount('trickplay', { workers: [] }, 500)
    expect(await screen.findByRole('alert')).toHaveTextContent('Нет связи')
    expect(screen.queryByTestId('where')).toBeNull()
  })
})
