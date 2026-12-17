// The player page in «Смотреть вместе» (`?together=<id>`): it joins last, starts where the session is, follows the
// session to another title, and keeps the session on the address of the next episode (until it is left).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { TogetherJoin, TogetherState } from '../../api/types'
import type { UpNext } from '../../player/VideoPlayer'
import { session } from '../../state/session'

interface Seen {
  itemId: number
  startSec: number
  together?: { join?: TogetherJoin; joinedAt?: number; notice?: string; onSession?: (id: number) => void }
  next?: UpNext
}
const seen: Seen[] = []
vi.mock('../../player/VideoPlayer', () => ({
  VideoPlayer: (p: Seen & { title: string; together?: Seen['together'] }) => {
    seen.push({ itemId: p.itemId, startSec: p.startSec, together: p.together, next: p.next })
    return null
  },
}))

import { Player } from '../Player'

const adult = { id: 2, name: 'Мама', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: false, maxRating: null }
const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
const base = { subtitle: '', poster: '', backdrop: '', logo: '', progress: 0, onServer: true, overview: '', genres: [], cast: [], inWatchlist: false, actions: { play: true, toDevice: false, toServer: false, watchNow: false } }
const file = { id: 5, name: 'e1.mkv', size: 1, durationMs: 600_000, audio: [], subs: [] }
const items: Record<number, object> = {
  7: { ...base, id: 7, kind: 'movie', title: 'Дюна', files: [file], seasons: [], progress: 0.5 },
  50: {
    ...base, id: 50, kind: 'series', title: 'Шоу', files: [],
    seasons: [{ id: 60, number: 1, title: '', episodes: [
      { ...base, id: 51, kind: 'episode', title: 'Один', seasonNo: 1, episodeNo: 1, watched: false },
      { ...base, id: 52, kind: 'episode', title: 'Два', seasonNo: 1, episodeNo: 2, watched: false },
    ] }],
  },
  51: { ...base, id: 51, kind: 'episode', title: 'Один', subtitle: 'Шоу · S1E1', seriesId: 50, seasonNo: 1, episodeNo: 1, files: [file], seasons: [] },
  52: { ...base, id: 52, kind: 'episode', title: 'Два', subtitle: 'Шоу · S1E2', seriesId: 50, seasonNo: 1, episodeNo: 2, files: [file], seasons: [] },
}

const SERVER_NOW = 1_700_000_000_000
const state = (over: Partial<TogetherState> = {}): TogetherState => ({ itemId: 7, position: 100, rate: 1, playing: true, atMs: SERVER_NOW - 30_000, by: 3, seq: 3, ...over })
const joinOf = (st: TogetherState, itemId = st.itemId || 7): TogetherJoin => ({
  session: {
    id: 5,
    item: { id: itemId, title: 'Дюна', poster: '' },
    host: { id: 3, name: 'Саша', avatar: 'grad-2' },
    members: [{ id: 2, name: 'Мама', avatar: 'grad-1', status: 'joined' }],
    state: st,
    serverMs: SERVER_NOW,
  },
  rtc: { url: 'http://x/api/together/rtc', token: 't' },
})

function Where() {
  const l = useLocation()
  return <p data-testid="where">{l.pathname + l.search}</p>
}

const calls: string[] = []
async function open(path: string, join: TogetherJoin | Response) {
  calls.length = 0
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      calls.push(url)
      if (url.endsWith('/api/login')) return json(adult)
      if (url.endsWith('/api/me/together/5/join')) return join instanceof Response ? join : json(join)
      const m = /\/api\/items\/(\d+)$/.exec(url)
      if (m && items[Number(m[1])]) return json(items[Number(m[1])])
      return json({})
    }),
  )
  await session.login(adult.id)
  render(
    <MemoryRouter initialEntries={[path]}>
      <Where />
      <Routes>
        <Route path="/watch/:id" element={<Player />} />
      </Routes>
    </MemoryRouter>,
  )
}

describe('the player page in a session', () => {
  beforeEach(() => {
    session.reset()
    seen.length = 0
  })
  afterEach(() => vi.unstubAllGlobals())

  it('joinsAfterTheTitleIsLoadedAndStartsWhereTheSessionIsNow', async () => {
    await open('/watch/7?together=5', joinOf(state()))
    await waitFor(() => expect(seen.length).toBeGreaterThan(0))
    const last = seen.at(-1)!
    // 100 s at the put, playing for the 30 s since: 130, not the profile's own resume place
    expect(last.startSec).toBeCloseTo(130, 0)
    expect(last.together?.join?.session.id).toBe(5)
    expect(typeof last.together?.joinedAt).toBe('number')
    const join = calls.findIndex((u) => u.endsWith('/join'))
    const title = calls.findIndex((u) => u.endsWith('/api/items/7'))
    expect(title).toBeGreaterThanOrEqual(0)
    expect(join).toBeGreaterThan(title)
  })

  it('aSessionNobodyHasPutAPlaceInStartsWhereThisProfileWould', async () => {
    await open('/watch/7?together=5', joinOf(state({ seq: 0, position: 0, playing: false, atMs: 0 })))
    await waitFor(() => expect(seen.length).toBeGreaterThan(0))
    // item 7 is half watched: 0.5 of 600 s
    expect(seen.at(-1)!.startSec).toBeGreaterThan(0)
  })

  it('aPausedPlaceIsTheSnapshotsOwn', async () => {
    await open('/watch/7?together=5', joinOf(state({ playing: false, position: 222 })))
    await waitFor(() => expect(seen.length).toBeGreaterThan(0))
    expect(seen.at(-1)!.startSec).toBe(222)
  })

  it('goesOnToTheTitleTheSessionMovedToSinceTheInvitation', async () => {
    await open('/watch/51?together=5', joinOf(state({ itemId: 52, position: 0, playing: true, atMs: SERVER_NOW }), 52))
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/watch/52?together=5'))
    await waitFor(() => expect(seen.at(-1)?.itemId).toBe(52))
  })

  it('theNextEpisodeKeepsTheSessionOnItsAddress', async () => {
    await open('/watch/51?together=5', joinOf(state({ itemId: 51 }), 51))
    await waitFor(() => expect(seen.at(-1)?.next).toBeTruthy())
    expect(seen.at(-1)!.next!.id).toBe(52)
    act(() => seen.at(-1)!.next!.play())
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/watch/52?together=5'))
  })

  it('aSessionLeftIsNotOnTheNextEpisodesAddress', async () => {
    await open('/watch/51?together=5', joinOf(state({ itemId: 51 }), 51))
    await waitFor(() => expect(seen.at(-1)?.next).toBeTruthy())
    act(() => seen.at(-1)!.together!.onSession!(0))
    await waitFor(() => expect(seen.at(-1)?.next).toBeTruthy())
    act(() => seen.at(-1)!.next!.play())
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent(/^\/watch\/52$/))
  })

  it('aSessionOpenedFromThePlayerGoesOnTheNextEpisodesAddress', async () => {
    await open('/watch/51', joinOf(state({ itemId: 51 }), 51))
    await waitFor(() => expect(seen.at(-1)?.next).toBeTruthy())
    act(() => seen.at(-1)!.together!.onSession!(8))
    await waitFor(() => expect(seen.at(-1)?.next).toBeTruthy())
    act(() => seen.at(-1)!.next!.play())
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/watch/52?together=8'))
  })

  it('aPlayerWithoutASessionJoinsNothing', async () => {
    await open('/watch/7', joinOf(state()))
    await waitFor(() => expect(seen.length).toBeGreaterThan(0))
    expect(calls.some((u) => u.includes('/together/'))).toBe(false)
    expect(seen.at(-1)!.together?.join).toBeUndefined()
  })

  it('aSessionThatCannotBeJoinedPlaysAloneAndSaysWhy', async () => {
    await open('/watch/7?together=5', json({ error: 'Приглашение устарело' }, 410))
    await waitFor(() => expect(seen.length).toBeGreaterThan(0))
    const last = seen.at(-1)!
    expect(last.itemId).toBe(7)
    // no session on the player, a note saying why, and the title starts where this profile would
    expect(last.together?.join).toBeUndefined()
    expect(last.together?.notice).toMatch(/Приглашение устарело/)
    expect(last.startSec).toBeGreaterThan(0)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('aSessionThatCannotBeJoinedIsNotOnTheNextEpisodesAddress', async () => {
    await open('/watch/51?together=5', json({ error: 'Сеанс заполнен' }, 409))
    await waitFor(() => expect(seen.at(-1)?.next).toBeTruthy())
    act(() => seen.at(-1)!.next!.play())
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent(/^\/watch\/52$/))
  })
})
