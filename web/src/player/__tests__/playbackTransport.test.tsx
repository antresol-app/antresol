// What the player tells «Смотреть вместе»: a play or pause that comes from the element itself (a media key, a
// headset, the picture-in-picture window, the button), once a first picture was shown; not the load's own play, not
// the title's end, not a refused autoplay. And whether the first frame is up (the first load is not a stall).
import { describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { MediaFile } from '../../api/types'

vi.mock('../../api/client', async (orig) => ({
  ...(await orig<typeof import('../../api/client')>()),
  stopHls: vi.fn(() => Promise.resolve()),
  touchHls: vi.fn(() => new Promise(() => {})),
}))
vi.mock('hls.js', () => {
  class FakeHls {
    static Events = { ERROR: 'error' }
    static ErrorTypes = { NETWORK_ERROR: 'networkError' }
    static isSupported = () => false
    on() {}
    loadSource() {}
    attachMedia() {}
    destroy() {}
  }
  return { default: FakeHls }
})

import { usePlayback, type PlaybackTransport } from '../usePlayback'

async function setup() {
  const start = vi.fn(() => Promise.resolve({ mode: 'direct', url: '/api/stream/1', startSec: 0, durationMs: 600_000, audioIndex: 0, audio: [], subtitles: [] }))
  const video = document.createElement('video')
  let paused = true
  Object.defineProperty(video, 'paused', { get: () => paused, configurable: true })
  video.play = () => ((paused = false), Promise.resolve())
  video.pause = () => {
    paused = true
  }
  const seen: PlaybackTransport[] = []
  const hook = renderHook(() =>
    usePlayback({
      videoRef: { current: video },
      parts: [{ id: 1, durationMs: 600_000 } as MediaFile],
      startSec: 0,
      caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
      onFinished: () => {},
      onTransport: (e) => seen.push(e),
      start: start as never,
    }),
  )
  await waitFor(() => expect(start).toHaveBeenCalled())
  return { video, seen, ...hook, set: (p: boolean) => (paused = p) }
}

describe('usePlayback tells the session of the element’s play and pause', () => {
  it('notTheLoadsOwnPlayBeforeAnyPictureWasShown', async () => {
    const s = await setup()
    act(() => s.result.current.mediaProps.onPlay())
    act(() => s.result.current.mediaProps.onPause())
    expect(s.seen).toEqual([])
  })

  it('aPauseAndAPlayAfterTheFirstPictureAreReported', async () => {
    const s = await setup()
    act(() => s.result.current.mediaProps.onPlaying())
    act(() => s.result.current.mediaProps.onPause())
    act(() => s.result.current.mediaProps.onPlay())
    expect(s.seen).toEqual([{ kind: 'pause' }, { kind: 'play' }])
  })

  it('theEndOfTheTitlesOwnPauseIsNotReported', async () => {
    const s = await setup()
    act(() => s.result.current.mediaProps.onPlaying())
    Object.defineProperty(s.video, 'ended', { get: () => true, configurable: true })
    act(() => s.result.current.mediaProps.onPause())
    expect(s.seen).toEqual([])
  })

  it('theButtonIsReportedByTheEventItCausesNotTwice', async () => {
    const s = await setup()
    act(() => s.result.current.mediaProps.onPlaying())
    s.set(false)
    act(() => s.result.current.toggle())
    // the element's pause event follows the call
    act(() => s.result.current.mediaProps.onPause())
    expect(s.seen).toEqual([{ kind: 'pause' }])
  })

  it('theFirstFrameIsUpOnlyAfterTheFirstCanPlay', async () => {
    const s = await setup()
    expect(s.result.current.framed()).toBe(false)
    act(() => s.result.current.mediaProps.onCanPlay())
    expect(s.result.current.framed()).toBe(true)
  })
})
