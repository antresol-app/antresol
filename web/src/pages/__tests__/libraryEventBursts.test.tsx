// An addon's import or a scan sends library.updated many times over: each page
// answers a burst with one reload, and none while its tab is hidden.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router'
import type { ReactElement } from 'react'
import { MusicHome } from '../music/MusicHome'
import { Playlist } from '../music/Playlist'
import { BooksHome } from '../books/BooksHome'
import { BookDetail } from '../books/BookDetail'
import { ComicSeries } from '../books/ComicSeries'
import { AudiobookDetail } from '../books/AudiobookDetail'
import { Requests } from '../manage/Requests'

class Source {
  static last: Source
  static readonly CLOSED = 2
  readyState = 1
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  onmessage: unknown = null
  listeners = new Map<string, (m: { data: string }) => void>()
  constructor() {
    Source.last = this
  }
  addEventListener(t: string, f: (m: { data: string }) => void) {
    this.listeners.set(t, f)
  }
  close() {}
}

const PAGES: [string, ReactElement][] = [
  ['Музыка', <MusicHome />],
  ['плейлист', <Playlist />],
  ['Книги', <BooksHome />],
  ['книга', <BookDetail />],
  ['комикс', <ComicSeries />],
  ['аудиокнига', <AudiobookDetail />],
  ['Запросы', <Requests />],
]

describe('library.updated in a burst', () => {
  let asked: number
  beforeEach(() => {
    asked = 0
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    vi.stubGlobal('EventSource', Source)
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        asked++
        return new Response('{}', { status: 404 })
      }),
    )
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it.each(PAGES)('%s: one reload', async (_name, page) => {
    const view = render(
      <MemoryRouter initialEntries={['/x/1']}>
        <Routes>
          <Route path="/x/:id" element={page} />
        </Routes>
      </MemoryRouter>,
    )
    await act(() => vi.advanceTimersByTimeAsync(10))
    const first = asked
    const emit = () => act(() => Source.last.listeners.get('library.updated')!({ data: '{}' }))
    emit()
    emit()
    emit()
    expect(asked).toBe(first)
    await act(() => vi.advanceTimersByTimeAsync(500))
    // one load's requests again, not three
    expect(asked - first).toBeGreaterThan(0)
    expect(asked - first).toBeLessThanOrEqual(first)
    view.unmount()
  })
})
