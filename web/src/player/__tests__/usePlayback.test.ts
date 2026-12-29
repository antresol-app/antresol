// usePlayback's last word on a slow source (an addon's input): a stream
// that keeps stalling ends in the core's own «Источник не отдаёт данные»;
// any other source keeps the plain playback error.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { MediaFile } from '../../api/types'
import { MAX_RESTARTS } from '../recovery'

vi.mock('../../api/client', async (orig) => ({
  ...(await orig<typeof import('../../api/client')>()),
  stopHls: vi.fn(() => Promise.resolve()),
  touchHls: vi.fn(() => new Promise(() => {})),
}))

// the hls.js instances made, with what they were given
const hlsMade = vi.hoisted(() => [] as { src: string; config: Record<string, unknown>; emit: (data: unknown) => void }[])
vi.mock('hls.js', () => {
  class FakeHls {
    static Events = { ERROR: 'error' }
    static ErrorTypes = { NETWORK_ERROR: 'networkError' }
    static isSupported = () => false
    private rec: (typeof hlsMade)[number]
    constructor(config: Record<string, unknown>) {
      this.rec = { src: '', config, emit: () => {} }
      hlsMade.push(this.rec)
    }
    on(_ev: string, f: (e: unknown, data: unknown) => void) {
      this.rec.emit = (data) => f('error', data)
    }
    loadSource(src: string) {
      this.rec.src = src
    }
    attachMedia() {}
    destroy() {}
  }
  return { default: FakeHls }
})

import { touchHls } from '../../api/client'
import { setDataSaver } from '../dataSaver'
import { finalError, streamError, usePlayback } from '../usePlayback'

afterEach(() => vi.restoreAllMocks())

async function failUntilError(slowSource: boolean) {
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
  vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
  const start = vi.fn(() =>
    Promise.resolve({ mode: 'direct', url: '/media/1', startSec: 0, durationMs: 60_000, audioIndex: 1, audio: [], subtitles: [] }),
  )
  const video = document.createElement('video')
  // MEDIA_ERR_NETWORK: on a slow source the source, not the device
  Object.defineProperty(video, 'error', { get: () => ({ code: 2 }) })
  const { result } = renderHook(() =>
    usePlayback({
      videoRef: { current: video },
      parts: [{ id: 0, durationMs: 60_000 } as MediaFile],
      startSec: 0,
      caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
      onFinished: () => {},
      start: start as never,
      slowSource,
    }),
  )
  for (let n = 1; n <= MAX_RESTARTS + 2 && !result.current.error; n++) {
    await waitFor(() => expect(start.mock.calls.length).toBeGreaterThanOrEqual(n))
    await waitFor(() => expect(video.getAttribute('src')).toBeTruthy())
    act(() => result.current.mediaProps.onError())
  }
  await waitFor(() => expect(result.current.error).toBeTruthy())
  return result.current.error
}

describe('usePlayback: a slow source', () => {
  it("stalled is the source's on a slow source", async () => {
    expect(await failUntilError(true)).toBe('Источник не отдаёт данные')
  })

  it('another source: the plain playback error', async () => {
    expect(await failUntilError(false)).toBe(finalError())
  })
})

describe('usePlayback: a stream', () => {
  it('stream mode plays hls directly and treats 410 as stale', async () => {
    hlsMade.length = 0
    vi.mocked(touchHls).mockClear()
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    let n = 0
    // an addon's stream: its own proxy URL, played as it is (no core HLS session)
    const start = vi.fn(async () => {
      n++
      return {
        mode: 'stream', kind: 'hls', url: `/api/addons/a/x/s/sid${n}/index.m3u8`, session: `sid${n}`, startSec: 0,
        audio: [], audioIndex: -1, subtitles: [], quality: { options: ['1080p', '720p'], current: '720p' },
      }
    })
    const stop = vi.fn(() => Promise.resolve())
    const video = document.createElement('video')
    const { result } = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts: [{ id: 0, name: 'Фильм', size: 0, audio: [], subs: [] } as MediaFile],
        startSec: 30,
        caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
        onFinished: () => {},
        start: start as never,
        stream: { stop, initialQuality: '720p' },
      }),
    )
    await waitFor(() => expect(hlsMade.length).toBe(1))
    expect(hlsMade[0]!.src).toBe('/api/addons/a/x/s/sid1/index.m3u8')
    // the whole video from 0: hls.js starts at the position itself
    expect(hlsMade[0]!.config).toMatchObject({ startPosition: 30, startFragPrefetch: true })
    expect(start.mock.calls[0]).toMatchObject([{}, { quality: '720p', startSec: 30 }])
    expect(result.current.mode).toBe('stream')
    expect(result.current.stream).toBe(true)
    expect(result.current.streamQuality).toEqual({ options: ['1080p', '720p'], current: '720p' })
    act(() => result.current.mediaProps.onCanPlay())
    // a 410 on a segment, not even fatal: a stale link, played again fresh
    act(() => hlsMade[0]!.emit({ fatal: false, type: 'networkError', response: { code: 410 } }))
    await waitFor(() => expect(start).toHaveBeenCalledTimes(2))
    expect(start.mock.calls[1]).toMatchObject([{}, { refresh: true, replaceSession: 'sid1' }])
    await waitFor(() => expect(hlsMade.length).toBe(2))
    // a 404 that is not fatal is hls.js's to retry
    act(() => hlsMade[1]!.emit({ fatal: false, type: 'networkError', response: { code: 404 } }))
    expect(start).toHaveBeenCalledTimes(2)
    act(() => hlsMade[1]!.emit({ fatal: false, type: 'networkError', response: { code: 410 } }))
    await waitFor(() => expect(start).toHaveBeenCalledTimes(3))
    await waitFor(() => expect(hlsMade.length).toBe(3))
    act(() => hlsMade[2]!.emit({ fatal: false, type: 'networkError', response: { code: 410 } }))
    await waitFor(() => expect(result.current.error).toBe(streamError()))
    expect(streamError()).toBe('Источник не отвечает')
    expect(stop).toHaveBeenCalledWith('sid3', false)
    expect(touchHls).not.toHaveBeenCalled()
  })

  it("an older server's answer (mode «online») still plays as a stream", async () => {
    hlsMade.length = 0
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    const start = vi.fn(async () => ({ mode: 'online', kind: 'mp4', url: '/s/1/blob', session: 's1', startSec: 0, audio: [], audioIndex: -1, subtitles: [] }))
    const video = document.createElement('video')
    const { result } = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts: [{ id: 0, name: 'Фильм', size: 0, audio: [], subs: [] } as MediaFile],
        startSec: 0,
        caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
        onFinished: () => {},
        start: start as never,
        stream: { stop: () => Promise.resolve() },
      }),
    )
    await waitFor(() => expect(video.getAttribute('src')).toBe('/s/1/blob'))
    expect(result.current.mode).toBe('stream')
    expect(hlsMade.length).toBe(0)
  })
})

describe('usePlayback: a stream of no known length', () => {
  // an addon's stream whose length the page has not read (or never gets: an endless playlist)
  it('seeks and skips where asked, not to 0', async () => {
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    const start = vi.fn(async () => ({ mode: 'stream', kind: 'mp4', url: '/s/1/blob', session: 's1', startSec: 0, audio: [], audioIndex: -1, subtitles: [] }))
    const video = document.createElement('video')
    // jsdom keeps no playback position: one the test moves
    let at = 0
    Object.defineProperty(video, 'currentTime', { configurable: true, get: () => at, set: (v: number) => void (at = v) })
    const { result } = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts: [{ id: 0, name: 'Фильм', size: 0, audio: [], subs: [] } as MediaFile],
        startSec: 0,
        caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
        onFinished: () => {},
        start: start as never,
        stream: { stop: () => Promise.resolve() },
      }),
    )
    await waitFor(() => expect(video.getAttribute('src')).toBe('/s/1/blob'))
    act(() => result.current.mediaProps.onCanPlay())
    expect(result.current.total).toBe(0)
    act(() => result.current.seek(120))
    expect(at).toBe(120)
    act(() => result.current.skip(10))
    expect(at).toBe(130)
    act(() => result.current.skip(-200))
    expect(at).toBe(0)
  })
})

describe('usePlayback: parts whose length item info does not know', () => {
  // two parts of 14 s each; `known` is what the item info says of them (0: the probe has not reached the file)
  function mount(known: [number, number], startSec: number) {
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    const start = vi.fn(async (file: MediaFile) => ({
      mode: 'direct', url: `/media/${file.id}`, startSec: 0, durationMs: 14_000, audioIndex: 1, audio: [], subtitles: [],
    }))
    const video = document.createElement('video')
    const parts = [10, 11].map((id, i) => ({ id, name: `Фильм cd${i + 1}`, size: 0, durationMs: known[i], audio: [], subs: [] }) as MediaFile)
    const hook = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts,
        startSec,
        caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
        onFinished: () => {},
        start: start as never,
      }),
    )
    return { ...hook, start, video }
  }
  /** What each /api/play asked: the file and where in it. */
  const asked = (start: ReturnType<typeof mount>['start']) => start.mock.calls.map((c) => [c[0].id, (c as unknown as [unknown, { startSec: number }])[1].startSec])

  it('a start that lies in part 2 is found from the lengths the answers give, not from zeros', async () => {
    const { result, start, video } = mount([0, 0], 25)
    await waitFor(() => expect(video.getAttribute('src')).toBe('/media/11'))
    // part 1 was asked first (its length is what tells where 25 s is), then part 2 at 25 - 14
    expect(asked(start)).toEqual([[10, 0], [11, 11]])
    expect(result.current.part).toBe(1)
    expect(result.current.total).toBe(28)
    expect(result.current.durRef.current).toEqual([14, 14])
  })

  it('a start at the beginning stays in part 1 (all zeros do not mean the last part)', async () => {
    const { result, start, video } = mount([0, 0], 0)
    await waitFor(() => expect(video.getAttribute('src')).toBe('/media/10'))
    expect(asked(start)).toEqual([[10, 0]])
    expect(result.current.part).toBe(0)
  })

  it('a start inside part 1 stays there once its answer gives the length', async () => {
    const { result, start, video } = mount([0, 0], 5)
    await waitFor(() => expect(video.getAttribute('src')).toBe('/media/10'))
    await waitFor(() => expect(asked(start)).toEqual([[10, 0], [10, 5]]))
    expect(result.current.part).toBe(0)
    expect(result.current.durRef.current).toEqual([14, 0])
  })

  it('lengths item info knows are used as they are: one answer, no extra ask', async () => {
    const { result, start, video } = mount([14_000, 14_000], 25)
    await waitFor(() => expect(video.getAttribute('src')).toBe('/media/11'))
    expect(asked(start)).toEqual([[11, 11]])
    expect(result.current.part).toBe(1)
  })

  it('a length item info has wrong is corrected by the answer for that part', async () => {
    // item info says 20 s for a 14 s part: 16 s is 2 s into part 2, not 16 s into part 1
    const { result, start, video } = mount([20_000, 14_000], 16)
    await waitFor(() => expect(video.getAttribute('src')).toBe('/media/11'))
    expect(asked(start)).toEqual([[10, 16], [11, 2]])
    expect(result.current.part).toBe(1)
    expect(result.current.durRef.current).toEqual([14, 14])
  })
})

describe('usePlayback: «Экономия трафика»', () => {
  const caps = { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] }

  // plays one part and returns the body of its first POST /api/play
  async function firstBody(initialQuality: 'auto' | 'original' | '1080' | '720' | '480') {
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    const start = vi.fn(async () => ({ mode: 'direct', url: '/media/1', startSec: 0, durationMs: 60_000, audioIndex: 1, audio: [], subtitles: [] }))
    const video = document.createElement('video')
    const { unmount } = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts: [{ id: 0, durationMs: 60_000 } as MediaFile],
        startSec: 0,
        caps: caps as never,
        initialQuality,
        onFinished: () => {},
        start: start as never,
      }),
    )
    await waitFor(() => expect(start).toHaveBeenCalled())
    unmount()
    return (start.mock.calls[0] as unknown as [MediaFile, { quality: string; caps: Record<string, unknown> }])[1]
  }

  afterEach(() => localStorage.clear())

  it('sends what the menu chose, the caps as they are, while off', async () => {
    expect(await firstBody('auto')).toMatchObject({ quality: 'auto', caps })
    expect((await firstBody('720')).caps).not.toHaveProperty('maxHeight')
  })

  it('asks for 480p and caps height and bitrate while on, whatever the menu chose', async () => {
    setDataSaver(true)
    for (const q of ['auto', 'original', '1080', '720', '480'] as const) {
      expect(await firstBody(q)).toMatchObject({ quality: '480', caps: { ...caps, maxHeight: 480, maxBitrate: 2_000_000 } })
    }
  })

  it('reads the switch at each play: a switch needs no restart, the next play follows it', async () => {
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    const start = vi.fn(async () => ({ mode: 'direct', url: '/media/1', startSec: 0, durationMs: 60_000, audioIndex: 1, audio: [], subtitles: [] }))
    const video = document.createElement('video')
    const { result } = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts: [{ id: 0, durationMs: 60_000 } as MediaFile],
        startSec: 0,
        caps: caps as never,
        initialQuality: '1080',
        onFinished: () => {},
        start: start as never,
      }),
    )
    await waitFor(() => expect(start).toHaveBeenCalledTimes(1))
    expect(start.mock.calls[0]).toMatchObject([{}, { quality: '1080' }])
    setDataSaver(true)
    act(() => result.current.chooseQuality('720'))
    await waitFor(() => expect(start).toHaveBeenCalledTimes(2))
    expect(start.mock.calls[1]).toMatchObject([{}, { quality: '480', caps: { maxHeight: 480, maxBitrate: 2_000_000 } }])
  })
})

describe('usePlayback: seeks that need a new session', () => {
  async function mount() {
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    const start = vi.fn(async (_f: unknown, body: { startSec: number }) => ({
      mode: 'transcode', url: '/api/hls/s/index.m3u8', startSec: body.startSec, durationMs: 3_600_000, audioIndex: -1, audio: [], subtitles: [],
    }))
    const video = document.createElement('video')
    Object.defineProperty(video, 'canPlayType', { value: () => 'maybe' })
    const hook = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts: [{ id: 0, durationMs: 3_600_000 } as MediaFile],
        startSec: 1000,
        caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
        onFinished: () => {},
        start: start as never,
      }),
    )
    await act(() => vi.advanceTimersByTimeAsync(0))
    return { ...hook, start, video }
  }
  const starts = (start: { mock: { calls: unknown[][] } }) => start.mock.calls.map((c) => (c[1] as { startSec: number }).startSec)
  afterEach(() => vi.useRealTimers())

  it('the first is asked at once, a held key’s repeats once, where they ended', async () => {
    vi.useFakeTimers()
    const { result, start } = await mount()
    act(() => result.current.skip(-10))
    expect(starts(start)).toEqual([1000, 990])
    for (let n = 0; n < 10; n++) {
      await act(() => vi.advanceTimersByTimeAsync(33))
      act(() => result.current.skip(-10))
      // the shown place moves with every press
      expect(result.current.time).toBe(980 - n * 10)
    }
    expect(start).toHaveBeenCalledTimes(2)
    await act(() => vi.advanceTimersByTimeAsync(300))
    expect(starts(start)).toEqual([1000, 990, 890])
    // quiet again: the next press is at once
    act(() => result.current.skip(-10))
    expect(starts(start)).toEqual([1000, 990, 890, 880])
  })

  it('the old session playing on does not move the place back while a seek waits', async () => {
    vi.useFakeTimers()
    const { result, start, video } = await mount()
    act(() => result.current.skip(-10))
    await act(() => vi.advanceTimersByTimeAsync(0))
    act(() => result.current.skip(-10))
    act(() => result.current.mediaProps.onTimeUpdate())
    expect(video.getAttribute('src')).toBeTruthy()
    expect(result.current.time).toBe(980)
    expect(result.current.position()).toBe(980)
    // another load meanwhile (a quality change) goes to the queued place, and the queue is done
    act(() => result.current.chooseQuality('720p' as never))
    await act(() => vi.advanceTimersByTimeAsync(1000))
    expect(starts(start)).toEqual([1000, 990, 980])
  })

  it('a waiting seek is dropped when the player goes away', async () => {
    vi.useFakeTimers()
    const { result, start, unmount } = await mount()
    act(() => result.current.skip(-10))
    act(() => result.current.skip(-10))
    unmount()
    await act(() => vi.advanceTimersByTimeAsync(1000))
    expect(start).toHaveBeenCalledTimes(2)
  })
})

describe('usePlayback: playback that resumes while a wait is checked', () => {
  afterEach(() => vi.useRealTimers())

  it.each([
    ['start', 30_000],
    ['stall', 20_000],
  ])('the %s check does nothing', async (phase, after) => {
    vi.useFakeTimers()
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    let answer: (v: { running: boolean; segments: number }) => void = () => {}
    vi.mocked(touchHls).mockImplementation(() => new Promise((r) => (answer = r as typeof answer)))
    const start = vi.fn(async () => ({ mode: 'transcode', url: '/api/hls/s/index.m3u8', startSec: 0, durationMs: 60_000, audioIndex: -1, audio: [], subtitles: [] }))
    const video = document.createElement('video')
    Object.defineProperty(video, 'canPlayType', { value: () => 'maybe' })
    const { result } = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts: [{ id: 0, durationMs: 60_000 } as MediaFile],
        startSec: 0,
        caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
        onFinished: () => {},
        start: start as never,
      }),
    )
    await act(() => vi.advanceTimersByTimeAsync(0))
    if (phase === 'stall') {
      act(() => result.current.mediaProps.onCanPlay())
      act(() => result.current.mediaProps.onWaiting())
    }
    await act(() => vi.advanceTimersByTimeAsync(after))
    // the picture comes while the heartbeat is out
    act(() => {
      result.current.mediaProps.onCanPlay()
      result.current.mediaProps.onPlaying()
    })
    await act(async () => answer({ running: false, segments: 0 }))
    // nothing re-armed: no later check, no restart
    vi.mocked(touchHls).mockClear()
    vi.mocked(touchHls).mockImplementation(() => Promise.resolve({ running: false, segments: 0 }) as never)
    await act(() => vi.advanceTimersByTimeAsync(after + 1000))
    expect(start).toHaveBeenCalledTimes(1)
    expect(result.current.error).toBeNull()
    expect(result.current.waiting).toBe(false)
  })
})

describe('usePlayback: paused stays paused', () => {
  async function watching() {
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    const start = vi.fn(() =>
      Promise.resolve({ mode: 'direct', url: '/media/1', startSec: 0, durationMs: 60_000, audioIndex: 1, audio: [], subtitles: [] }),
    )
    const video = document.createElement('video')
    const { result } = renderHook(() =>
      usePlayback({
        videoRef: { current: video },
        parts: [{ id: 0, durationMs: 60_000 } as MediaFile, { id: 1, durationMs: 60_000 } as MediaFile],
        startSec: 0,
        caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
        onFinished: () => {},
        start: start as never,
      }),
    )
    await waitFor(() => expect(play).toHaveBeenCalledTimes(1))
    act(() => result.current.mediaProps.onCanPlay())
    act(() => result.current.mediaProps.onPlaying())
    return { result, start, play, video }
  }

  it('a seek into the next part and another quality keep a paused film paused', async () => {
    const { result, start, play, video } = await watching()
    act(() => result.current.mediaProps.onPause())
    act(() => result.current.seek(90))
    await waitFor(() => expect(start).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(video.getAttribute('src')).toBeTruthy())
    expect(play).toHaveBeenCalledTimes(1)
    // the picture is there for the new place: no spinner, no start timer running
    act(() => result.current.mediaProps.onLoadedMetadata())
    expect(result.current.waiting).toBe(false)
    act(() => result.current.chooseQuality('720'))
    await waitFor(() => expect(start).toHaveBeenCalledTimes(3))
    await waitFor(() => expect(video.getAttribute('src')).toBeTruthy())
    expect(play).toHaveBeenCalledTimes(1)
  })

  it('a paused reload keeps no spinner up when the phone «waits» for data it will not fetch', async () => {
    const { result, start, video } = await watching()
    act(() => result.current.mediaProps.onPause())
    act(() => result.current.seek(90))
    await waitFor(() => expect(start).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(video.getAttribute('src')).toBeTruthy())
    // iOS stops at the metadata; the seek to the place then says «waiting», with no «canplay» to come
    act(() => result.current.mediaProps.onLoadedMetadata())
    act(() => result.current.mediaProps.onWaiting())
    expect(result.current.waiting).toBe(false)
    // played, it waits as any video does
    act(() => result.current.mediaProps.onPlay())
    act(() => result.current.mediaProps.onWaiting())
    expect(result.current.waiting).toBe(true)
  })

  it('a paused film that had its picture still spins while a seek fetches', async () => {
    const { result } = await watching()
    act(() => result.current.mediaProps.onPause())
    act(() => result.current.mediaProps.onWaiting())
    expect(result.current.waiting).toBe(true)
  })

  it('a film that was playing goes on after a seek into the next part', async () => {
    const { result, play } = await watching()
    act(() => result.current.seek(90))
    await waitFor(() => expect(play).toHaveBeenCalledTimes(2))
  })

  it('after «play» it goes on again across reloads', async () => {
    const { result, play } = await watching()
    act(() => result.current.mediaProps.onPause())
    act(() => result.current.mediaProps.onPlay())
    act(() => result.current.chooseQuality('720'))
    await waitFor(() => expect(play).toHaveBeenCalledTimes(2))
  })
})
