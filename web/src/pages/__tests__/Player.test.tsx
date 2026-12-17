// The player page names what the addons' track actions are of: a movie
// itself, an episode its series; a member of a «Семья» chooses between the
// Family's place and its own mark before it starts.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router'
import type { TrackActionItem } from '../../addons/registry'
import type { SendToPayload } from '../../api/types'
import { session } from '../../state/session'

const seen: (TrackActionItem | undefined)[] = []
const sends: (SendToPayload | undefined)[] = []
const starts: number[] = []
vi.mock('../../player/VideoPlayer', () => ({
  VideoPlayer: (p: { trackActionItem?: TrackActionItem; startSec: number; sendTo?: SendToPayload }) => {
    seen.push(p.trackActionItem)
    sends.push(p.sendTo)
    starts.push(p.startSec)
    return null
  },
}))

import { nextEpisode, Player } from '../Player'

const adult = { id: 2, name: 'Мама', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: false, maxRating: null }
const json = (b: unknown) => new Response(JSON.stringify(b), { status: 200, headers: { 'Content-Type': 'application/json' } })
const base = { subtitle: '', poster: '', backdrop: '', logo: '', progress: 0, onServer: true, overview: '', genres: [], cast: [], inWatchlist: false, actions: { play: true, toDevice: false, toServer: false, watchNow: false } }
const file = { id: 5, name: 'e1.mkv', size: 1, durationMs: 60000, audio: [], subs: [] }
const items: Record<number, object> = {
  7: { ...base, id: 7, kind: 'movie', title: 'Дюна', files: [file], seasons: [] },
  50: { ...base, id: 50, kind: 'series', title: 'Шоу', files: [], seasons: [{ id: 60, number: 1, title: '', episodes: [
    { ...base, id: 51, kind: 'episode', title: 'Один', seasonNo: 1, episodeNo: 1, watched: true },
    { ...base, id: 52, kind: 'episode', title: 'Два', seasonNo: 1, episodeNo: 2, watched: false },
  ] }], next: { ...base, id: 52, kind: 'episode', title: 'Два', seasonNo: 1, episodeNo: 2, watched: false } },
  51: { ...base, id: 51, kind: 'episode', title: 'Один', subtitle: 'Шоу · S1E1', seriesId: 50, seasonNo: 1, episodeNo: 1, files: [file], seasons: [] },
  52: { ...base, id: 52, kind: 'episode', title: 'Два', subtitle: 'Шоу · S1E2', seriesId: 50, seasonNo: 1, episodeNo: 2, files: [file], seasons: [] },
  8: { ...base, id: 8, kind: 'movie', title: 'Дюна: часть вторая', progress: 65 / 600, files: [{ ...file, id: 6, durationMs: 600_000 }], seasons: [] },
  41: { ...base, id: 41, kind: 'episode', title: 'Пилот', subtitle: 'Миллиарды · S1E1', seriesId: 40, seasonNo: 1, episodeNo: 1, files: [file], seasons: [] },
  40: { ...base, id: 40, kind: 'series', title: 'Миллиарды', files: [], seasons: [] },
}

async function play(id: number) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/api/login')) return json(adult)
      const m = /\/api\/items\/(\d+)$/.exec(url)
      if (m && items[Number(m[1])]) return json(items[Number(m[1])])
      return json({})
    }),
  )
  await session.login(adult.id)
  render(
    <MemoryRouter initialEntries={[`/watch/${id}`]}>
      <Routes>
        <Route path="/watch/:id" element={<Player />} />
      </Routes>
    </MemoryRouter>,
  )
  await waitFor(() => expect(seen.length).toBeGreaterThan(0))
}

describe('the player page’s track-action item', () => {
  beforeEach(() => {
    session.reset()
    seen.length = 0
    sends.length = 0
    starts.length = 0
  })
  afterEach(() => vi.unstubAllGlobals())

  it('an episode passes its series as the track-action item', async () => {
    await play(41)
    expect(seen.at(-1)).toEqual({ id: 40, title: 'Миллиарды', kind: 'series' })
  })

  it('a movie passes itself', async () => {
    await play(7)
    expect(seen.at(-1)).toEqual({ id: 7, title: 'Дюна', kind: 'movie' })
  })

  // «Продолжить на TV» sends the title being watched: the movie, or the episode (not its series)
  it('a movie is sent as itself', async () => {
    await play(7)
    expect(sends.at(-1)).toEqual({ item: { id: 7 } })
  })

  it('an episode is sent as the episode', async () => {
    await play(41)
    expect(sends.at(-1)).toEqual({ item: { id: 41 } })
  })
})

// The movie 8 was watched by the Family up to 1:05, over the member's own 0:43.
const viaFamily = { id: 3, name: 'Семья' }
const progress8 = {
  positionMs: 65_000, durationMs: 600_000, finished: false, locator: '', fraction: 65 / 600, updatedAt: '2026-12-01T11:00:00.000Z',
  own: { itemId: 8, positionMs: 43_000, played: false }, viaFamily,
}
const restored8 = { ...progress8, positionMs: 43_000, fraction: 43 / 600, own: null, viaFamily: null }

describe('the player offers the member’s own mark', () => {
  beforeEach(() => {
    session.reset()
    seen.length = 0
    sends.length = 0
    starts.length = 0
  })
  afterEach(() => vi.unstubAllGlobals())

  /** `entry`: how the player is opened; `answer`: what GET /api/progress/8 says. */
  async function open(entry: string | { pathname: string; state: object }, answer: object = progress8, answers: Record<number, object> = {}) {
    const posts: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        if (url.endsWith('/api/login')) return json(adult)
        if (init?.method === 'POST' && /\/api\/progress\/\d+\/own$/.test(url)) {
          posts.push(url)
          return json(restored8)
        }
        const pm = /\/api\/progress\/(\d+)$/.exec(url)
        if (pm && answers[Number(pm[1])]) return json(answers[Number(pm[1])])
        if (url.endsWith('/api/progress/8')) return json(posts.length > 0 ? restored8 : answer)
        const m = /\/api\/items\/(\d+)$/.exec(url)
        if (m && items[Number(m[1])]) return json(items[Number(m[1])])
        return json({})
      }),
    )
    await session.login(adult.id)
    render(
      <MemoryRouter initialEntries={[entry]}>
        <Routes>
          <Route path="/watch/:id" element={<Player />} />
        </Routes>
      </MemoryRouter>,
    )
    return posts
  }

  it('playerOffersOwnMark: opened from «Продолжить» it asks before it starts; the Family’s place or the own mark', async () => {
    const posts = await open('/watch/8')
    expect(await screen.findByRole('heading', { name: 'Откуда продолжить?' })).toBeInTheDocument()
    expect(seen).toHaveLength(0) // nothing plays before the choice
    expect(screen.getByRole('button', { name: 'Продолжить с 1:05 · Семья' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Моя отметка · 0:43' }))
    await waitFor(() => expect(starts).toEqual([43]))
    expect(posts).toEqual(['/api/progress/8/own'])
    expect(screen.queryByRole('heading', { name: 'Откуда продолжить?' })).toBeNull()
  })

  it('the Family’s place starts where the item is, and nothing is sent', async () => {
    const posts = await open('/watch/8')
    await userEvent.click(await screen.findByRole('button', { name: 'Продолжить с 1:05 · Семья' }))
    await waitFor(() => expect(starts).toEqual([65]))
    expect(posts).toEqual([])
  })

  it('a position asked for plays at once', async () => {
    await open('/watch/8?t=0')
    await waitFor(() => expect(starts).toEqual([0]))
    expect(screen.queryByRole('heading', { name: 'Откуда продолжить?' })).toBeNull()
  })

  it('a choice already made on the title’s page plays at once', async () => {
    await open({ pathname: '/watch/8', state: { ownChosen: true } })
    await waitFor(() => expect(starts).toEqual([65]))
    expect(screen.queryByRole('heading', { name: 'Откуда продолжить?' })).toBeNull()
  })

  it('no own mark, nothing to choose', async () => {
    await open('/watch/8', { ...progress8, own: null })
    await waitFor(() => expect(starts).toEqual([65]))
    expect(screen.queryByRole('heading', { name: 'Откуда продолжить?' })).toBeNull()
  })

  it('the episode the show resumes at offers the show’s own mark: going back plays that episode from its place', async () => {
    const own = { itemId: 51, season: 1, episode: 1, positionMs: 20_000, played: false }
    const posts = await open('/watch/52', progress8, {
      52: { ...progress8, positionMs: 0, fraction: 0, own: null },
      50: { ...progress8, positionMs: 0, fraction: 0, own },
    })
    expect(await screen.findByRole('button', { name: 'Смотреть С1, Э2 · Семья' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Моя отметка · С1, Э1 0:20' }))
    await waitFor(() => expect(starts).toEqual([20]))
    expect(posts).toEqual(['/api/progress/50/own'])
    expect(seen.at(-1)).toEqual({ id: 50, title: 'Шоу', kind: 'series' })
  })
})

// «Следующая серия» is the next one in order, whatever episode the show resumes at: S1E4 → S1E5, never a later
// season's episode that has progress (series.next).
describe('the next episode', () => {
  const ep = (id: number, seasonNo: number, episodeNo: number) => ({ ...base, id, kind: 'episode', title: `E${id}`, seasonNo, episodeNo, watched: false })
  const show = {
    ...base,
    id: 90,
    kind: 'series',
    title: 'Шоу',
    files: [],
    seasons: [
      { id: 93, number: 3, title: '', episodes: [ep(301, 3, 1), ep(302, 3, 2)] },
      { id: 91, number: 1, title: '', episodes: [ep(105, 1, 5), ep(104, 1, 4)] },
      { id: 90, number: 0, title: '', episodes: [ep(1, 0, 1)] },
      { id: 92, number: 2, title: '', episodes: [ep(201, 2, 1)] },
    ],
    next: ep(302, 3, 2),
  } as unknown as Parameters<typeof nextEpisode>[0]

  it('is strictly the next in order, not where the show resumes further on', () => {
    expect(nextEpisode(show, 104)?.id).toBe(105)
  })

  it('crosses into the next season, and the specials come last', () => {
    expect(nextEpisode(show, 105)?.id).toBe(201)
    expect(nextEpisode(show, 302)?.id).toBe(1)
    expect(nextEpisode(show, 1)).toBeUndefined()
  })

  it('an episode the show does not list has none', () => {
    expect(nextEpisode(show, 999)).toBeUndefined()
  })
})
