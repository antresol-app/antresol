// The browser retries a dropped event stream by itself but gives up on a refused one (a proxy's 502
// during a restart, a 401): the stream is then opened again here, with a growing delay.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render } from '@testing-library/react'
import { onEvents, useEvents } from '../events'

const OPEN = 1
const CLOSED = 2

class Source {
  static all: Source[] = []
  readyState = 0
  closed = false
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  onmessage: unknown = null
  constructor(readonly url: string) {
    Source.all.push(this)
  }
  addEventListener() {}
  close() {
    this.closed = true
    this.readyState = CLOSED
  }
  fail(state: number) {
    this.readyState = state
    this.onerror?.()
  }
}

/** The nth stream opened so far. */
const nth = (i: number) => Source.all[i]!

function Listener() {
  useEvents(() => {})
  return null
}

describe('the event stream after a refused connection', () => {
  beforeEach(() => {
    Source.all = []
    vi.useFakeTimers()
    vi.stubGlobal('EventSource', Source)
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('leaves a stream the browser is retrying alone', () => {
    const { unmount } = render(<Listener />)
    nth(0).fail(0)
    vi.advanceTimersByTime(120_000)
    expect(Source.all).toHaveLength(1)
    unmount()
  })

  it('opens a new stream 5 s after a closed one, then 10, 20, 40, 60 s, and starts over once connected', () => {
    const { unmount } = render(<Listener />)
    for (const wait of [5_000, 10_000, 20_000, 40_000, 60_000, 60_000]) {
      const n = Source.all.length
      Source.all.at(-1)!.fail(CLOSED)
      vi.advanceTimersByTime(wait - 1)
      expect(Source.all).toHaveLength(n)
      vi.advanceTimersByTime(1)
      expect(Source.all).toHaveLength(n + 1)
    }
    const last = Source.all.at(-1)!
    last.readyState = OPEN
    act(() => last.onopen?.())
    last.fail(CLOSED)
    vi.advanceTimersByTime(5_000)
    expect(Source.all).toHaveLength(8)
    unmount()
  })

  it('says «open» to the subscribers that asked when the new stream connects', () => {
    const opened = vi.fn()
    const off = onEvents(opened, ['open'])
    nth(0).fail(CLOSED)
    vi.advanceTimersByTime(5_000)
    act(() => nth(1).onopen?.())
    expect(opened).toHaveBeenCalledTimes(1)
    off()
  })

  it('does not reopen once the last subscriber has gone', () => {
    const { unmount } = render(<Listener />)
    nth(0).fail(CLOSED)
    unmount()
    vi.advanceTimersByTime(120_000)
    expect(Source.all).toHaveLength(1)
  })

  it('does not wait out the delay when the tab comes back or the network does', () => {
    const { unmount } = render(<Listener />)
    nth(0).fail(CLOSED)
    act(() => {
      window.dispatchEvent(new Event('online'))
    })
    expect(Source.all).toHaveLength(2)
    vi.advanceTimersByTime(120_000)
    expect(Source.all).toHaveLength(2) // the timer was dropped with it
    nth(1).fail(CLOSED)
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    expect(Source.all).toHaveLength(3)
    unmount()
  })
})
