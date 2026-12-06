import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { FamilyMember } from '../../api/types'
import { TitleFamily, useTitleFamily, titlePlayPath } from '../FamilyProgress'

const member = (over: Partial<FamilyMember>): FamilyMember => ({
  userId: 2,
  name: 'Daria',
  avatar: 'grad-3',
  isKid: false,
  itemId: 0,
  addonId: 'seed',
  positionMs: 43_000,
  durationMs: 3_000_000,
  fraction: 0.014,
  finished: false,
  updatedAt: new Date(Date.now() - 2 * 3600_000).toISOString(),
  ...over,
})

const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

function Where() {
  const l = useLocation()
  return <p data-testid="where">{l.pathname + l.search}</p>
}

/** The title page's «Семья» under a router, so that the jump can be seen. */
function Page({ kind, members }: { kind: 'movie' | 'series'; members: FamilyMember[] }) {
  return (
    <MemoryRouter initialEntries={[`/title/${kind}/7`]}>
      <Routes>
        <Route path="/title/:kind/:id" element={<TitleFamily kind={kind} tmdbId={7} members={members} />} />
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>
  )
}

describe('TitleFamily', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('says where a profile stopped and takes the place over before it opens the addon’s player', async () => {
    const calls: [string, string | undefined, unknown][] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push([String(input), init?.method, init?.body ? JSON.parse(String(init.body)) : undefined])
        return new Response(null, { status: 204 })
      }),
    )
    render(<Page kind="movie" members={[member({})]} />)
    const line = screen.getByRole('button', { name: 'Daria: 0:43 — продолжить отсюда' })
    await userEvent.click(line)
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/addons/seed/play/movie/7?s=0&e=0&t=43'))
    // only this profile's place is asked to be taken over: the server and the addon copy theirs
    expect(calls).toEqual([['/api/title/movie/7/adopt', 'POST', { userId: 2, addonId: 'seed' }]])
  })

  it('names the episode of a series and opens it', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response(null, { status: 204 })))
    render(<Page kind="series" members={[member({ name: 'Boris', userId: 3, season: 1, episode: 2, positionMs: 3_723_000 })]} />)
    await userEvent.click(screen.getByRole('button', { name: 'Boris: С1 Э2 · 1:02:03 — продолжить отсюда' }))
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/addons/seed/play/series/7?s=1&e=2&t=3723'))
  })

  it('is not there when nobody has a place to continue from', () => {
    const none = [member({ finished: true }), member({ userId: 3, next: true, positionMs: 0 }), member({ userId: 4, addonId: undefined })]
    const { container } = render(<Page kind="series" members={none} />)
    expect(container).toBeEmptyDOMElement()
    expect(screen.queryByRole('button')).toBeNull()
  })

  it('stays on the page and says so when the server refuses', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({ error: 'Серия недоступна' }, 409)))
    render(<Page kind="series" members={[member({ season: 1, episode: 2 })]} />)
    await userEvent.click(screen.getByRole('button', { name: /продолжить отсюда/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Серия недоступна')
    expect(screen.queryByTestId('where')).toBeNull()
    expect(screen.getByRole('button', { name: /продолжить отсюда/ })).toBeEnabled()
  })

  it('builds the addon’s player path from the place', () => {
    expect(titlePlayPath('series', 1399, member({ addonId: 'a b', season: 2, episode: 5, positionMs: 61_900 }))).toBe('/addons/a%20b/play/series/1399?s=2&e=5&t=61')
  })
})

describe('useTitleFamily', () => {
  afterEach(() => vi.unstubAllGlobals())

  function Probe({ enabled }: { enabled: boolean }) {
    const ms = useTitleFamily('series', 42, enabled)
    return <p data-testid="names">{ms.map((m) => m.name).join(',')}</p>
  }

  it('asks the title’s family and keeps the members', async () => {
    const fetch = vi.fn(async (_input: RequestInfo | URL) => json({ members: [member({}), member({ userId: 3, name: 'Boris' })] }))
    vi.stubGlobal('fetch', fetch)
    render(<Probe enabled />)
    await waitFor(() => expect(screen.getByTestId('names')).toHaveTextContent('Daria,Boris'))
    expect(fetch.mock.calls[0]?.[0]).toBe('/api/title/series/42/family')
  })

  it('asks nothing when it is off, and shows nobody on an error', async () => {
    const fetch = vi.fn(async () => json({ error: 'x' }, 404))
    vi.stubGlobal('fetch', fetch)
    const { rerender } = render(<Probe enabled={false} />)
    expect(fetch).not.toHaveBeenCalled()
    rerender(<Probe enabled />)
    await waitFor(() => expect(fetch).toHaveBeenCalled())
    expect(screen.getByTestId('names')).toHaveTextContent('')
  })
})
