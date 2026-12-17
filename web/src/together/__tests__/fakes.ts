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
  buffering = false
  rate = 1
  blocked = false
  gain = 1
  seeks: number[] = []
  rates: number[] = []
  plays = 0
  pauses = 0
  itemChanges: number[] = []
  position = () => {
    if (this.paused || this.buffering) return this.base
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
      paused: () => this.paused,
      buffering: () => this.buffering,
      blocked: () => this.blocked,
      play: () => {
        this.sync()
        this.paused = false
        this.plays++
      },
      pause: () => {
        this.sync()
        this.paused = true
        this.pauses++
      },
      seek: (to) => {
        this.seeks.push(to)
        this.base = to
        this.at = Date.now()
      },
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
}
