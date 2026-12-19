// The hook with a fake room: the state a peer sends reaches the player's hands (or does not, when it is old), a
// peer who waits holds the film and puts «Ожидаем: …» on the screen, a hello is answered, and the session ends on the
// server's word or on the viewer's own.
import { act, render, renderHook, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { TogetherJoin, TogetherMember, TogetherState } from '../../api/types'
import type { RoomConnector, TogetherApi } from '../engine'
import type { TogetherMessage } from '../protocol'
import type { RoomHandlers } from '../roomClient'
import { TogetherOverlay } from '../TogetherOverlay'
import { useTogether } from '../useTogether'
import { FakeVideo, installEventSource, json } from './fakes'

const ME = { id: 1, name: 'Мама' }
const member = (id: number, name: string): TogetherMember => ({ id, name, avatar: 'grad-1', status: 'joined' })
const members = [member(1, 'Мама'), member(2, 'Саша')]
const baseState = (over: Partial<TogetherState> = {}): TogetherState => ({ itemId: 7, position: 100, rate: 1, playing: true, atMs: Date.now(), by: 2, seq: 3, ...over })

function setup() {
  const sent: TogetherMessage[] = []
  let handlers!: RoomHandlers
  const disconnect = vi.fn()
  const setBalance = vi.fn()
  const connect: RoomConnector = vi.fn(async (_url, _token, h) => {
    handlers = h
    return {
      setMic: async () => true,
      setBalance,
      disconnect,
      send: (m: TogetherMessage) => {
        sent.push(m)
        return true
      },
    }
  })
  const video = new FakeVideo()
  const port = video.port()
  const join: TogetherJoin = {
    session: { id: 5, item: { id: 7, title: 'Дюна', poster: '' }, host: { id: 2, name: 'Саша', avatar: 'grad-2' }, members, state: baseState(), serverMs: Date.now() },
    rtc: { url: 'https://home.example/api/together/rtc', token: 'tok' },
  }
  const server: TogetherApi = {
    putState: async (_id, s) => ({ state: s, stale: false }),
    getSession: async () => join.session,
    clock: async () => ({ serverMs: Date.now() }),
    join: async () => join,
  }
  const onEnd = vi.fn()
  return { sent, handlers: () => handlers, setBalance, disconnect, connect, video, port, join, server, onEnd }
}

const hear = (h: RoomHandlers, m: TogetherMessage) => act(() => h.onMessage(m, { identity: 'u2', name: 'Саша' }))

describe('useTogether', () => {
  let source: ReturnType<typeof installEventSource>
  const fetchMock = vi.fn(async () => json({}))
  beforeEach(() => {
    vi.useFakeTimers({ now: 1_700_000_000_000 })
    source = installEventSource()
    vi.stubGlobal('fetch', fetchMock)
    fetchMock.mockClear()
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  async function mount(s = setup()) {
    const hook = renderHook(() => useTogether({ join: s.join, me: ME, port: s.port, onEnd: s.onEnd, connect: s.connect, server: s.server }))
    await act(async () => {
      await vi.advanceTimersByTimeAsync(900)
    })
    return { ...s, hook }
  }

  it('theBalanceIsLoadedFromThisDevicesStorageGivenToTheRoomAndSavedWhenMoved', async () => {
    localStorage.setItem('together.balance', '0.8')
    const s = await mount()
    expect(s.hook.result.current.balance).toBe(0.8)
    expect(s.handlers().balance).toBe(0.8)
    act(() => s.hook.result.current.setBalance(0.2))
    expect(s.hook.result.current.balance).toBe(0.2)
    expect(s.setBalance).toHaveBeenLastCalledWith(0.2)
    expect(localStorage.getItem('together.balance')).toBe('0.2')
    s.hook.unmount()
    localStorage.clear()
  })

  it('joinsTheRoomWithTheJoinsAddressAndTokenAndIsActive', async () => {
    const s = await mount()
    expect(s.connect).toHaveBeenCalledWith('https://home.example/api/together/rtc', 'tok', expect.anything())
    expect(s.hook.result.current.active).toBe(true)
    expect(s.hook.result.current.view?.link).toBe('connected')
    expect(s.sent).toEqual([{ t: 'hello' }])
    s.hook.unmount()
  })

  it('aStateWithAGreaterSeqMovesThePlayerAndASmallerOneDoesNot', async () => {
    const s = await mount()
    await hear(s.handlers(), { t: 'state', s: baseState({ seq: 2, position: 500 }) })
    expect(s.video.seeks).toEqual([])
    await hear(s.handlers(), { t: 'state', s: baseState({ seq: 4, position: 500, atMs: Date.now() }) })
    expect(s.video.seeks).toEqual([500])
    // a slight drift is the speed's business, not a seek
    await hear(s.handlers(), { t: 'state', s: baseState({ seq: 5, position: s.video.position() + 0.6, atMs: Date.now() }) })
    expect(s.video.seeks).toEqual([500])
    expect(s.video.rates).toEqual([1.05])
    s.hook.unmount()
  })

  it('aWaitFromAnotherPausesTheFilmAndTheScreenSaysWhoWeAreWaitingFor', async () => {
    const s = await mount()
    await hear(s.handlers(), { t: 'wait', by: 2, waiting: true })
    expect(s.video.paused).toBe(true)
    const view = s.hook.result.current.view!
    render(<TogetherOverlay view={view} people={members} chromeShown onStartWithout={() => {}} />)
    expect(screen.getByTestId('together-wait')).toHaveTextContent('Ожидаем: Саша')
    // Саша has a face with «загружает» under it, the one waiting with him «на месте»
    expect(screen.getByLabelText('Саша, загружает')).toBeInTheDocument()
    // not for twenty seconds: no «Начать без него» yet
    expect(screen.queryByRole('button', { name: /Начать без/ })).toBeNull()
    await hear(s.handlers(), { t: 'wait', by: 2, waiting: false })
    expect(s.video.paused).toBe(false)
    expect(s.hook.result.current.view?.waiting).toBeNull()
    s.hook.unmount()
  })

  it('startWithoutHimShowsAfterTwentySecondsAndGoesOn', async () => {
    const s = await mount()
    await hear(s.handlers(), { t: 'wait', by: 2, waiting: true })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_500)
    })
    const view = s.hook.result.current.view!
    const onStart = vi.fn()
    render(<TogetherOverlay view={view} people={members} chromeShown onStartWithout={onStart} />)
    const btn = screen.getByRole('button', { name: 'Начать без них' })
    btn.click()
    expect(onStart).toHaveBeenCalled()
    act(() => s.hook.result.current.startWithout())
    expect(s.video.paused).toBe(false)
    s.hook.unmount()
  })

  it('aHelloIsAnsweredWithTheStateHeld', async () => {
    const s = await mount()
    s.sent.length = 0
    await hear(s.handlers(), { t: 'hello' })
    expect(s.sent).toHaveLength(1)
    expect(s.sent[0]).toMatchObject({ t: 'state', s: { seq: 3, itemId: 7 } })
    s.hook.unmount()
  })

  it('theLocalPlayersOwnPauseGoesOutAsTheNextSeq', async () => {
    const s = await mount()
    s.sent.length = 0
    s.video.paused = true
    act(() => s.hook.result.current.transport({ kind: 'pause' }))
    expect(s.sent[0]).toMatchObject({ t: 'state', s: { playing: false, seq: 4, by: 1 } })
    s.hook.unmount()
  })

  it('theServersEndedEventEndsTheSessionAndTheRoomIsLeft', async () => {
    const s = await mount()
    act(() => source().emit('together.ended', { sessionId: 5, userIds: [1] }))
    expect(s.onEnd).toHaveBeenCalledWith('ended')
    expect(s.disconnect).toHaveBeenCalled()
    s.hook.unmount()
  })

  it('anEventOfAnotherSessionIsNotOurs', async () => {
    const s = await mount()
    act(() => source().emit('together.ended', { sessionId: 99, userIds: [1] }))
    expect(s.onEnd).not.toHaveBeenCalled()
    s.hook.unmount()
  })

  it('leavingTellsTheServerAndThePlayerGoesOnAlone', async () => {
    const s = await mount()
    act(() => s.hook.result.current.leave())
    expect(s.onEnd).toHaveBeenCalledWith('left')
    expect(s.disconnect).toHaveBeenCalled()
    const urls = fetchMock.mock.calls.map((c) => String((c as unknown[])[0]))
    expect(urls.some((u) => u.endsWith('/api/me/together/5/leave'))).toBe(true)
    s.hook.unmount()
  })

  const leaves = () => fetchMock.mock.calls.filter((c) => String((c as unknown[])[0]).endsWith('/leave'))
  const pagehide = (persisted: boolean) => window.dispatchEvent(Object.assign(new Event('pagehide'), { persisted }))

  it('aPageThatGoesIntoTheBackForwardCacheDoesNotLeaveTheSession', async () => {
    const s = await mount()
    fetchMock.mockClear()
    pagehide(true)
    expect(leaves()).toHaveLength(0)
    // and the place is asked for again when it comes back
    const asked = vi.spyOn(s.server, 'getSession')
    window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }))
    expect(asked).toHaveBeenCalled()
    s.hook.unmount()
  })

  it('aPageThatIsClosedLeavesTheSession', async () => {
    const s = await mount()
    fetchMock.mockClear()
    pagehide(false)
    expect(leaves()).toHaveLength(1)
    s.hook.unmount()
  })

  it('withoutAJoinThereIsNoSessionAndNoRoom', async () => {
    const s = setup()
    const hook = renderHook(() => useTogether({ join: null, me: ME, port: s.port, onEnd: s.onEnd, connect: s.connect, server: s.server }))
    expect(hook.result.current.active).toBe(false)
    expect(s.connect).not.toHaveBeenCalled()
    hook.unmount()
  })

  it('unmountingWithoutLeavingLeavesTheSessionALittleLaterUnlessANewPlayerTakesItUp', async () => {
    const s = await mount()
    s.hook.unmount()
    fetchMock.mockClear()
    // the next episode's player joins the same session at once: the leave is cancelled
    const again = renderHook(() => useTogether({ join: s.join, me: ME, port: s.port, onEnd: s.onEnd, connect: s.connect, server: s.server }))
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000)
    })
    expect(fetchMock.mock.calls.some((c) => String((c as unknown[])[0]).endsWith('/leave'))).toBe(false)
    again.unmount()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000)
    })
    expect(fetchMock.mock.calls.some((c) => String((c as unknown[])[0]).endsWith('/leave'))).toBe(true)
  })
})
