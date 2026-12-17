// The invitation to watch together reaches somebody who is already watching: the banner stands over the route table's
// full-window screens (the player has no shell around it), at the top centre, and «Позже» only hides it.
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { RouterProvider, createMemoryRouter } from 'react-router'
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { session } from '../../state/session'
import { FakeEventSource, installEventSource, json } from '../../together/__tests__/fakes'
import { routes } from '../routes'

// the screens themselves are not what is tested (they load hls.js, a media pipeline, the reader's engines)
vi.mock('../../pages/Player', () => ({ Player: () => <div data-testid="player" /> }))
vi.mock('../../pages/InputPlayer', () => ({ InputPlayer: () => <div data-testid="player" /> }))
vi.mock('../../pages/tv', () => ({ LivePlayer: () => <div data-testid="player" /> }))
vi.mock('../../reader/ReadRoute', () => ({ ReadRoute: () => <div data-testid="player" /> }))

const user = { id: 1, name: 'Мама', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: false, maxRating: null }

describe('the invitation banner over the player', () => {
  let source: ReturnType<typeof installEventSource>
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input)
    if (url.endsWith('/api/login')) return json(user)
    if (url.endsWith('/api/me/together')) return json([])
    return json({})
  })

  // the app keeps one event stream per tab (api/events.ts) and it outlives a test: the stand-in is installed once
  beforeAll(() => {
    source = installEventSource()
  })
  afterAll(() => {
    vi.unstubAllGlobals()
    FakeEventSource.all = []
  })
  beforeEach(async () => {
    fetchMock.mockClear()
    vi.stubGlobal('fetch', fetchMock)
    session.reset()
    await session.login(user.id)
  })
  afterEach(() => {
    cleanup()
    session.reset()
  })

  const invite = (id = 5, title = 'Дюна') =>
    act(() => source().emit('together.invited', { sessionId: id, userIds: [1], from: { id: 2, name: 'Саша', avatar: 'grad-2' }, item: { id: 9, title, poster: '' } }))

  async function openPlayer(path = '/watch/7') {
    const router = createMemoryRouter(routes, { initialEntries: [path] })
    render(<RouterProvider router={router} />)
    expect(await screen.findByTestId('player')).toBeInTheDocument()
    // the player covers the window: no shell around it, so the banner cannot be the shell's
    expect(document.getElementById('main')).toBeNull()
    await waitFor(() => expect(FakeEventSource.all.length).toBeGreaterThan(0))
    return router
  }

  it('standsOverThePlayerWhenTheInvitationComes', async () => {
    await openPlayer()
    expect(screen.queryByTestId('together-invite')).toBeNull()
    await invite()
    const banner = screen.getByTestId('together-invite')
    expect(banner).toHaveTextContent('Саша зовёт смотреть «Дюна»')
    expect(banner).toHaveAttribute('data-over', 'window')
  })

  it('standsOverTheOtherFullWindowScreensToo', async () => {
    for (const path of ['/play/input/7', '/tv/7', '/read/7']) {
      cleanup()
      const router = createMemoryRouter(routes, { initialEntries: [path] })
      render(<RouterProvider router={router} />)
      expect(await screen.findByTestId('player')).toBeInTheDocument()
      await waitFor(() => expect(FakeEventSource.all.length).toBeGreaterThan(0))
      await invite()
      expect(screen.getByTestId('together-invite')).toHaveAttribute('data-over', 'window')
    }
  })

  it('watchTakesTheViewerFromThePlayerIntoTheSession', async () => {
    const router = await openPlayer('/watch/7')
    await invite(5)
    await userEvent.click(screen.getByRole('button', { name: 'Смотреть' }))
    expect(router.state.location.pathname + router.state.location.search).toBe('/watch/9?together=5')
    expect(screen.queryByTestId('together-invite')).toBeNull()
  })

  it('laterOnlyHidesItAndItStaysHiddenAcrossScreens', async () => {
    const router = await openPlayer('/watch/7')
    await invite(5)
    await userEvent.click(screen.getByRole('button', { name: 'Позже' }))
    expect(screen.queryByTestId('together-invite')).toBeNull()
    // nothing is declined: the invitation stands on the server until it expires
    expect(fetchMock.mock.calls.some((c) => String((c as unknown[])[0]).endsWith('/decline'))).toBe(false)
    // the same instance serves the next screen: it is not asked again there
    await act(() => router.navigate('/watch/8'))
    expect(screen.queryByTestId('together-invite')).toBeNull()
    // another invitation is a new one
    await invite(6, 'Матрица')
    expect(screen.getByTestId('together-invite')).toHaveTextContent('«Матрица»')
  })

  it('anInvitationThatCameOnAPageIsStillThereWhenThePlayerOpens', async () => {
    const router = createMemoryRouter(routes, { initialEntries: ['/offline'] })
    render(<RouterProvider router={router} />)
    await waitFor(() => expect(FakeEventSource.all.length).toBeGreaterThan(0))
    await invite(5)
    // on a page it hangs under the navigation
    expect(screen.getByTestId('together-invite')).toHaveAttribute('data-over', 'page')
    await act(() => router.navigate('/watch/7'))
    expect(await screen.findByTestId('player')).toBeInTheDocument()
    expect(screen.getByTestId('together-invite')).toHaveAttribute('data-over', 'window')
    expect(screen.getByTestId('together-invite')).toHaveTextContent('«Дюна»')
  })

  it('movesIntoTheFullScreenElementSoTheViewerSeesIt', async () => {
    await openPlayer()
    const layer = document.createElement('div')
    document.body.appendChild(layer)
    Object.defineProperty(document, 'fullscreenElement', { configurable: true, get: () => layer })
    try {
      await invite()
      act(() => void document.dispatchEvent(new Event('fullscreenchange')))
      expect(layer.querySelector('[data-testid=together-invite]')).not.toBeNull()
    } finally {
      Reflect.deleteProperty(document, 'fullscreenElement')
      layer.remove()
    }
  })
})
