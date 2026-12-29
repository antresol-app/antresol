// On a phone the red bin of a playlist, a book, an audiobook and a comic is
// not a tap away beside «Слушать» and «Читать»: «Удалить…» is the last item of
// the «⋯» at the header's corner, and it asks. A wide window keeps the button.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactElement } from 'react'
import { MemoryRouter, Route, Routes } from 'react-router'
import { resetAudioForTests } from '../../player/audio/engine'
import { session } from '../../state/session'
import { setViewport } from '../../test/setup'
import { AudiobookDetail } from '../books/AudiobookDetail'
import { BookDetail } from '../books/BookDetail'
import { ComicSeries } from '../books/ComicSeries'
import { Playlist } from '../music/Playlist'

const admin = { id: 1, name: 'Папа', avatar: 'grad-3', hasPassword: false, isAdmin: true, isKid: false, maxRating: null }
const json = (b: unknown) => new Response(JSON.stringify(b), { status: 200, headers: { 'Content-Type': 'application/json' } })

const book = (kind: string) => ({
  card: { id: 5, kind, title: 'Название', subtitle: 'Автор', poster: '', backdrop: '', logo: '', progress: 0, onServer: true },
  kind, authors: ['Автор'], narrator: '', series: null, description: '', year: 2020, lang: 'ru',
  files: [{ id: 31, format: kind === 'audiobook' ? 'MP3' : 'EPUB', size: 1000, durationMs: kind === 'audiobook' ? 60_000 : 0 }],
  seriesId: 0, nextId: 0, readFileId: kind === 'book' ? 31 : 0, progress: null, want: false,
  durationMs: kind === 'audiobook' ? 60_000 : 0, chapters: [],
  volumes: kind === 'comic' ? [{ id: 6, kind: 'comic_volume', title: 'Том 1', subtitle: '', poster: '', backdrop: '', logo: '', progress: 0, onServer: true, pages: 6, direction: 'ltr', fileId: 31 }] : [],
  direction: '',
})
const playlist = {
  playlist: { id: 5, name: 'Название', trackCount: 1, durationMs: 1000, cover: '', covers: [], updatedAt: '2026-10-25T10:00:00Z' },
  tracks: [{ id: 1, title: 'Трек', artist: 'Артист', artistId: 1, albumId: 1, album: 'Альбом', discNo: 1, trackNo: 1, durationMs: 1000, fileId: 1, lossless: false, hasLyrics: false, cover: '', starred: false, idx: 0 }],
}

const PAGES: [name: string, answer: unknown, page: ReactElement, bin: string][] = [
  ['playlist', playlist, <Playlist />, 'Удалить плейлист'],
  ['book', book('book'), <BookDetail />, 'Удалить'],
  ['audiobook', book('audiobook'), <AudiobookDetail />, 'Удалить'],
  ['comic', book('comic'), <ComicSeries />, 'Удалить'],
]

async function open(answer: unknown, page: ReactElement) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/api/login')) return json(admin)
      if (url === '/api/books/5' || url === '/api/music/playlists/5') return json(answer)
      if (url.endsWith('/delete')) return json({ id: 5, kind: 'book', title: 'Название', size: 1000, files: 1, seasons: [], notes: [] })
      return new Response('{}', { status: 404 })
    }),
  )
  await session.login(admin.id)
  render(
    <MemoryRouter initialEntries={['/x/5']}>
      <Routes>
        <Route path="/x/:id" element={page} />
      </Routes>
    </MemoryRouter>,
  )
  await screen.findByRole('heading', { level: 1, name: 'Название' })
}

describe('a page with a «⋯» at its header on a phone', () => {
  beforeEach(() => resetAudioForTests())
  afterEach(() => {
    vi.unstubAllGlobals()
    resetAudioForTests()
    session.reset()
    setViewport(1440)
  })

  it.each(PAGES)('%s: «Удалить…» is last in the menu and asks', async (_name, answer, page, bin) => {
    setViewport(390)
    await open(answer, page)
    expect(screen.queryByRole('button', { name: bin })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Действия: Название' }))
    const items = within(screen.getByRole('menu')).getAllByRole('menuitem')
    expect(items.at(-1)).toHaveTextContent('Удалить…')
    await userEvent.click(items.at(-1)!)
    expect(await screen.findByRole('alertdialog')).toHaveTextContent('Название')
    await waitFor(() => expect(screen.queryByRole('menu')).toBeNull())
  })

  it.each(PAGES)('%s: a wide window keeps the button in the row', async (_name, answer, page, bin) => {
    await open(answer, page)
    expect(screen.getByRole('button', { name: bin })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Действия: Название' })).toBeNull()
  })
})
