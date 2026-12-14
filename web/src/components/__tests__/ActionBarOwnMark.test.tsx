// A member of a «Семья» who watched with it: «Продолжить с 1:05 · Семья» is the
// Family's place, «Вернуться к своей отметке С1, Э2 0:43» takes the member back
// to its own (POST /api/progress/{id}/own) and the main button follows.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { Episode, ItemDetail as Detail, ItemProgress } from '../../api/types'
import { ActionBar } from '../ActionBar'

const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

/** An episode of 10 minutes at 65 s (the Family's place). */
function episode(over: Partial<Detail> = {}): Detail {
  return {
    id: 21, kind: 'episode', title: 'Пилот', subtitle: '', poster: '', backdrop: '', logo: '', progress: 65 / 600, onServer: true,
    overview: '', genres: [], cast: [], seasons: [], inWatchlist: false,
    files: [{ id: 5, name: 'e2.mkv', size: 1, durationMs: 600_000, audio: [], subs: [] }],
    actions: { play: true, toServer: false, toDevice: false, watchNow: false }, ...over,
  }
}

const fam = (over: Partial<ItemProgress> = {}): ItemProgress => ({
  positionMs: 65_000, durationMs: 600_000, finished: false, locator: '', fraction: 65 / 600, updatedAt: '2026-12-01T11:00:00.000Z',
  own: { itemId: 21, season: 1, episode: 2, positionMs: 43_000, played: false },
  viaFamily: { id: 7, name: 'Семья' },
  ...over,
})

const restored: ItemProgress = fam({ positionMs: 43_000, fraction: 43 / 600, own: null, viaFamily: null })

/** The server: GET /api/progress/{id} is `first` until the member goes back (POST …/own), then `restored`. */
function server(first: ItemProgress | null) {
  let back = false
  const posts: string[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (init?.method === 'POST' && url.endsWith('/own')) {
        posts.push(url)
        back = true
        return json(restored)
      }
      if (url.includes('/api/progress/')) return first ? json(back ? restored : first) : json({}, 404)
      return json({})
    }),
  )
  return posts
}

describe('ActionBar: back to the member’s own mark', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('the Family’s place on the main button, the own mark on a second one; going back moves the main button', async () => {
    const posts = server(fam())
    const onChanged = vi.fn()
    render(<ActionBar item={episode()} onPlay={() => {}} onChanged={onChanged} />)

    const main = await screen.findByRole('button', { name: 'Продолжить с 1:05 · Семья' })
    expect(main).toBeInTheDocument()
    const back = await screen.findByRole('button', { name: 'Вернуться к своей отметке С1, Э2 0:43' })

    await userEvent.click(back)
    expect(posts).toEqual(['/api/progress/21/own'])
    expect(await screen.findByRole('button', { name: 'Продолжить с 0:43' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Вернуться к своей отметке/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /Семья/ })).toBeNull()
    expect(onChanged).toHaveBeenCalledTimes(1)
  })

  it('without an own mark there is no second button', async () => {
    server(fam({ own: null }))
    render(<ActionBar item={episode()} onPlay={() => {}} />)
    expect(await screen.findByRole('button', { name: 'Продолжить с 1:05 · Семья' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Вернуться к своей отметке/ })).toBeNull()
  })

  it('a profile with no Family, or a server that does not know the endpoint, sees the plain button', async () => {
    server(null)
    render(<ActionBar item={episode()} onPlay={() => {}} />)
    expect(await screen.findByRole('button', { name: 'Продолжить с 1:05' })).toBeInTheDocument()
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByRole('button', { name: /Вернуться к своей отметке/ })).toBeNull()
    expect(screen.queryByText(/Семья/)).toBeNull()
  })

  it('a series names the Family on «Продолжить С1, Э2» and offers the mark of its episode; a finished mark says so', async () => {
    const ep = (n: number): Episode => ({
      id: 20 + n, kind: 'episode', title: `E${n}`, subtitle: '', poster: '', backdrop: '', logo: '', progress: n === 2 ? 0.3 : 1, onServer: true,
      seasonNo: 1, episodeNo: n, durationMs: 600_000, watched: n !== 2,
    })
    const show = episode({
      id: 20, kind: 'series', progress: 0, files: [], next: ep(2),
      seasons: [{ id: 30, number: 1, title: '', episodes: [ep(1), ep(2)] }],
    })
    server(fam({ positionMs: 0, fraction: 0, own: { itemId: 21, season: 1, episode: 1, positionMs: 590_000, played: true } }))
    render(<ActionBar item={show} onPlay={() => {}} />)
    expect(await screen.findByRole('button', { name: 'Продолжить С1, Э2 · Семья' })).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Вернуться к своей отметке С1, Э1 просмотрено' })).toBeInTheDocument()
  })

  it('a failed return says so and keeps the buttons', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) =>
        init?.method === 'POST' ? json({ error: 'нет' }, 404) : String(input).includes('/api/progress/') ? json(fam()) : json({}),
      ),
    )
    render(<ActionBar item={episode()} onPlay={() => {}} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Вернуться к своей отметке С1, Э2 0:43' }))
    await waitFor(() => expect(screen.getByRole('alert')).toBeInTheDocument())
    expect(screen.getByRole('button', { name: 'Продолжить с 1:05 · Семья' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Вернуться к своей отметке С1, Э2 0:43' })).toBeEnabled()
  })
})
