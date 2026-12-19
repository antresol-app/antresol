// The player's side of a session: starts the engine when a join is there, hands it the player's port, passes on the
// server's together.* events, and says what the screen shows. Everything that talks to the voice room is behind a
// dynamic import, so the library for it loads only when somebody joins.
import { useCallback, useEffect, useRef, useState } from 'react'
import { getTogetherClock, getTogetherSession, joinTogether, leaveTogether, postTogetherDiag, putTogetherState } from '../api/client'
import { useEvents } from '../api/events'
import type { TogetherEventData, TogetherJoin } from '../api/types'
import { TogetherEngine, type Announce, type PlayerPort, type RoomConnector, type TogetherApi, type TogetherView, type Transport } from './engine'
import { loadBalance, saveBalance } from './balance'
import type { Reaction } from './protocol'

const api: TogetherApi = {
  putState: putTogetherState,
  getSession: (id) => getTogetherSession(id),
  clock: () => getTogetherClock(),
  join: (id) => joinTogether(id),
  diag: (id, d) => postTogetherDiag(id, d),
}

const connectLazily: RoomConnector = async (...args) => (await import('./roomClient')).connectRoom(...args)

// A player that goes on to the next episode is a new player (a new mount) for the same session: leaving the
// session on the server waits a moment, and a mount that takes the session up again cancels it.
const LEAVE_AFTER_MS = 4_000
const leaving = new Map<number, ReturnType<typeof setTimeout>>()

export interface UseTogetherOptions {
  /** The session's join (where and with what to enter the voice room); null: no session. */
  join: TogetherJoin | null
  me: { id: number; name: string } | null
  /** The player's hands; a new object each render is fine. */
  port: PlayerPort
  /** When (wall clock, ms) the join's answer came in, if it was before this player was built. */
  joinedAt?: number
  /** The viewer left, or the server ended the session: the player goes on alone. */
  onEnd: (why: 'left' | 'ended') => void
  /** Tests: where the voice room comes from and what the session's routes are. */
  connect?: RoomConnector
  server?: TogetherApi
}

export interface TogetherHandle {
  /** The session is on. */
  active: boolean
  view: TogetherView | null
  transport: (e: Transport) => void
  /** The player goes on to another title: `go` false (with why) when the session cannot go there. */
  announceItem: (id: number) => Promise<Announce>
  react: (e: Reaction) => void
  toggleMic: () => void
  /** The film/voices balance (0..1, this device's own, kept in the browser). */
  balance: number
  setBalance: (b: number) => void
  startWithout: () => void
  /** Leaves the session: the room, and the server's roster. The film plays on. */
  leave: () => void
}

export function useTogether({ join, joinedAt, me, port, onEnd, connect = connectLazily, server = api }: UseTogetherOptions): TogetherHandle {
  const portRef = useRef(port)
  portRef.current = port
  const endRef = useRef(onEnd)
  endRef.current = onEnd
  const engineRef = useRef<TogetherEngine | null>(null)
  const [view, setView] = useState<TogetherView | null>(null)
  const [balance, setBalanceState] = useState(loadBalance)
  const latestBalance = useRef(balance)
  const sessionId = join?.session.id ?? 0
  const token = join?.rtc.token ?? ''

  useEffect(() => {
    if (!join || !me) return
    const id = join.session.id
    clearTimeout(leaving.get(id))
    leaving.delete(id)
    // the engine asks the port at call time: the player's hands change with each render
    const proxy: PlayerPort = {
      get itemId() {
        return portRef.current.itemId
      },
      position: () => portRef.current.position(),
      duration: () => portRef.current.duration(),
      paused: () => portRef.current.paused(),
      loading: () => portRef.current.loading(),
      buffering: () => portRef.current.buffering(),
      ended: () => portRef.current.ended(),
      blocked: () => portRef.current.blocked(),
      play: () => portRef.current.play(),
      pause: () => portRef.current.pause(),
      seek: (to) => portRef.current.seek(to),
      rate: () => portRef.current.rate(),
      setRate: (r) => portRef.current.setRate(r),
      setGain: (g) => portRef.current.setGain(g),
      goToItem: (i) => portRef.current.goToItem(i),
    }
    const engine = new TogetherEngine({ join, me, port: proxy, connect, api: server, joinedAt, balance: latestBalance.current })
    engineRef.current = engine
    setView(engine.view)
    const off = engine.subscribe(() => setView(engine.view))
    void engine.start(join.rtc)
    // a closed tab leaves too (the session would stand with a member who is gone); a page that goes into the
    // back-forward cache (persisted) may come back, and then it is still in the session
    const hide = (e: Event) => {
      if (!(e as PageTransitionEvent).persisted) void leaveTogether(id, true).catch(() => undefined)
    }
    window.addEventListener('pagehide', hide)
    // the network is back, the tab is back: the place may have moved on
    const back = () => {
      if (document.visibilityState === 'visible') void engine.resync()
    }
    window.addEventListener('online', back)
    window.addEventListener('pageshow', back)
    document.addEventListener('visibilitychange', back)
    return () => {
      window.removeEventListener('pagehide', hide)
      window.removeEventListener('online', back)
      window.removeEventListener('pageshow', back)
      document.removeEventListener('visibilitychange', back)
      off()
      engine.stop()
      // gone from the page without «Выйти»: leaves, unless the next episode's player takes the session up at once
      if (engineRef.current === engine) {
        engineRef.current = null
        leaving.set(
          id,
          setTimeout(() => {
            leaving.delete(id)
            void leaveTogether(id).catch(() => undefined)
          }, LEAVE_AFTER_MS),
        )
      }
    }
    // one engine per join: a new render's port is read through portRef
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, token, me?.id])

  useEvents(
    (e) => {
      const d = e.data as TogetherEventData
      const engine = engineRef.current
      if (!engine || d?.sessionId !== sessionId) return
      if (e.type === 'together.ended') {
        engine.end()
        // nothing to leave on the server any more
        engineRef.current = null
        endRef.current('ended')
      } else void engine.resync()
    },
    join ? ['together.changed', 'together.ended'] : [],
  )

  const transport = useCallback((e: Transport) => engineRef.current?.transport(e), [])
  const announceItem = useCallback((id: number): Promise<Announce> => engineRef.current?.announceItem(id) ?? Promise.resolve({ go: true }), [])
  const react = useCallback((e: Reaction) => engineRef.current?.react(e), [])
  const toggleMic = useCallback(() => void engineRef.current?.toggleMic(), [])
  const setBalance = useCallback((b: number) => {
    latestBalance.current = b
    setBalanceState(b)
    saveBalance(b)
    engineRef.current?.setBalance(b)
  }, [])
  const startWithout = useCallback(() => engineRef.current?.startWithout(), [])
  const leave = useCallback(() => {
    const engine = engineRef.current
    if (!engine) return
    engine.stop()
    engineRef.current = null
    void leaveTogether(sessionId).catch(() => undefined)
    endRef.current('left')
  }, [sessionId])

  return { active: Boolean(join && me && view), view, transport, announceItem, react, toggleMic, balance, setBalance, startWithout, leave }
}
