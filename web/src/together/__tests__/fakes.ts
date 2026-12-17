// What the session's component tests share: an event stream the test can speak into, and the JSON answers.
import { vi } from 'vitest'
import type { PlayerPort } from '../engine'

type Listener = (m: MessageEvent) => void

/** A stand-in for EventSource: `emit` delivers a named event as the server would, `open` the reconnect. */
export class FakeEventSource {
  static all: FakeEventSource[] = []
  listeners = new Map<string, Listener[]>()
  onopen: (() => void) | null = null
  onmessage: unknown = null
  onerror: unknown = null
  readyState = 1
  constructor() {
    FakeEventSource.all.push(this)
  }
  addEventListener(type: string, l: Listener) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), l])
  }
  close() {
    this.readyState = 2
  }
  emit(type: string, data: unknown) {
    for (const l of this.listeners.get(type) ?? []) l({ data: JSON.stringify(data) } as MessageEvent)
  }
}

export function installEventSource() {
  FakeEventSource.all = []
  vi.stubGlobal('EventSource', FakeEventSource)
  return () => FakeEventSource.all[FakeEventSource.all.length - 1]!
}

export const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

/** A video that moves with the clock: position, paused, buffering, speed. */
export class FakeVideo {
  base = 100
  at = Date.now()
  paused = false
  /** The first frame has not been shown yet (the first load). */
  loading = false
  buffering = false
  /** Played to its end (a real element is then paused; a play() on it starts from the beginning). */
  ended = false
  dur = 3600
  rate = 1
  blocked = false
  gain = 1
  seeks: number[] = []
  rates: number[] = []
  plays = 0
  pauses = 0
  itemChanges: number[] = []
  /** What the element's events tell the player: a play or pause that really changed the element. */
  onEvent: ((kind: 'play' | 'pause') => void) | null = null
  position = () => {
    if (this.paused || this.buffering || this.ended) return this.base
    return this.base + ((Date.now() - this.at) / 1000) * this.rate
  }
  /** Freezes the position now (before a change of what moves it). */
  private sync() {
    this.base = this.position()
    this.at = Date.now()
  }
  port(): PlayerPort {
    return {
      itemId: 7,
      position: () => this.position(),
      duration: () => this.dur,
      paused: () => this.paused,
      loading: () => this.loading,
      buffering: () => this.buffering,
      ended: () => this.ended,
      blocked: () => this.blocked,
      play: () => {
        const was = this.paused
        if (this.ended) {
          this.ended = false
          this.base = 0
          this.at = Date.now()
        }
        this.sync()
        this.paused = false
        this.plays++
        if (was) this.onEvent?.('play')
      },
      pause: () => {
        const was = this.paused
        this.sync()
        this.paused = true
        this.pauses++
        if (!was) this.onEvent?.('pause')
      },
      seek: (to) => {
        this.seeks.push(to)
        // the player holds a seek to the title's last half second
        this.base = Math.min(to, Math.max(0, this.dur - 0.5))
        this.at = Date.now()
        this.ended = false
      },
      rate: () => this.rate,
      setRate: (r) => {
        this.sync()
        this.rate = r
        this.rates.push(r)
      },
      setGain: (g) => {
        this.gain = g
      },
      goToItem: (id) => this.itemChanges.push(id),
    }
  }
  setBuffering(b: boolean) {
    this.sync()
    this.buffering = b
  }
  /** A new source is attached (a part, a restarted transcode): the element's speed is back to 1 whatever was set. */
  reload() {
    this.sync()
    this.rate = 1
  }
  /** The title plays to its end: the element pauses itself and says so. */
  finish() {
    this.base = this.dur
    this.ended = true
    this.paused = true
  }
}
