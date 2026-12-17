// The system's media controls (keyboard media keys, a headset, the lock screen) go through the player's own play and
// pause, so «Смотреть вместе» hears of them (the browser's default acts on the element alone).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render } from '@testing-library/react'
import type { MediaFile } from '../../api/types'

vi.mock('hls.js', () => {
  class FakeHls {
    static Events = { ERROR: 'error' }
    static ErrorTypes = { NETWORK_ERROR: 'networkError' }
    static isSupported = () => true
    on() {}
    loadSource() {}
    attachMedia() {}
    destroy() {}
  }
  return { default: FakeHls }
})

import { VideoPlayer } from '../VideoPlayer'

const json = (b: unknown) => new Response(JSON.stringify(b), { status: 200, headers: { 'Content-Type': 'application/json' } })

describe('VideoPlayer: system media controls', () => {
  const handlers = new Map<string, (() => void) | null>()
  let paused = true
  const play = vi.fn(async () => {
    paused = false
  })
  const pause = vi.fn(() => {
    paused = true
  })
  beforeEach(() => {
    handlers.clear()
    paused = true
    play.mockClear()
    pause.mockClear()
    vi.stubGlobal('fetch', vi.fn(async () => json({})))
    vi.stubGlobal('MediaMetadata', class {})
    Object.defineProperty(navigator, 'mediaSession', {
      configurable: true,
      value: { metadata: null, setActionHandler: (name: string, fn: (() => void) | null) => void handlers.set(name, fn) },
    })
    Object.defineProperty(HTMLMediaElement.prototype, 'paused', { configurable: true, get: () => paused })
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockImplementation(play)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(pause)
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    delete (HTMLMediaElement.prototype as unknown as { paused?: unknown }).paused
    delete (navigator as unknown as { mediaSession?: unknown }).mediaSession
  })

  function mount() {
    const start = vi.fn(async () => ({ mode: 'direct', url: '/api/stream/5', startSec: 0, durationMs: 3_600_000, audioIndex: 0, audio: [], subtitles: [] }))
    return render(<VideoPlayer itemId={9} title="Дюна" parts={[{ id: 5, name: 'dune.mkv', durationMs: 3_600_000 } as MediaFile]} startSec={0} onClose={() => {}} start={start as never} />)
  }

  it('registersPlayAndPauseNotOnlyTheSkips', () => {
    mount()
    expect(handlers.get('play')).toBeTypeOf('function')
    expect(handlers.get('pause')).toBeTypeOf('function')
  })

  it('aPauseKeyPausesAPlayingVideoAndAPlayKeyPlaysAPausedOne', () => {
    mount()
    // the load's own pause and play are not the keys'
    pause.mockClear()
    play.mockClear()
    paused = false
    handlers.get('pause')!()
    expect(pause).toHaveBeenCalledTimes(1)
    // a pause key on a video that is paused already does nothing
    handlers.get('pause')!()
    expect(pause).toHaveBeenCalledTimes(1)
    handlers.get('play')!()
    expect(play).toHaveBeenCalledTimes(1)
    // and a play key on one that plays does nothing
    handlers.get('play')!()
    expect(play).toHaveBeenCalledTimes(1)
  })

  it('letsGoOfTheKeysWhenThePlayerGoes', () => {
    const view = mount()
    view.unmount()
    expect(handlers.get('play')).toBeNull()
    expect(handlers.get('pause')).toBeNull()
  })
})
