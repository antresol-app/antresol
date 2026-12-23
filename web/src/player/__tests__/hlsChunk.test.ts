// The hls.js chunk that failed to download once is asked for again.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { MediaFile } from '../../api/types'

const net = vi.hoisted(() => ({ down: true, loaded: [] as string[] }))
vi.mock('hls.js', () => {
  if (net.down) throw new Error('Failed to fetch dynamically imported module')
  class FakeHls {
    static Events = { ERROR: 'error' }
    on() {}
    loadSource(u: string) {
      net.loaded.push(u)
    }
    attachMedia() {}
    destroy() {}
  }
  return { default: FakeHls }
})
vi.mock('../../app/staleBuild', () => ({ reloadForNewBuild: vi.fn(() => false) }))

import { reloadForNewBuild } from '../../app/staleBuild'
import { usePlayback } from '../usePlayback'

afterEach(() => vi.restoreAllMocks())

describe('usePlayback: the hls.js chunk', () => {
  it('a failed download reloads the page, and a later play asks again', async () => {
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
    const start = vi.fn(async () => ({ mode: 'transcode', url: '/api/hls/s/index.m3u8', startSec: 0, durationMs: 60_000, audioIndex: -1, audio: [], subtitles: [] }))
    const { result } = renderHook(() =>
      usePlayback({
        videoRef: { current: document.createElement('video') },
        parts: [{ id: 0, durationMs: 60_000 } as MediaFile],
        startSec: 0,
        caps: { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] } as never,
        onFinished: () => {},
        start: start as never,
      }),
    )
    // no reload was possible (just done): the usual fallback, then the error
    await waitFor(() => expect(result.current.error).toBeTruthy())
    expect(reloadForNewBuild).toHaveBeenCalled()
    expect(net.loaded).toEqual([])
    net.down = false
    act(() => result.current.retry())
    await waitFor(() => expect(net.loaded).toEqual(['/api/hls/s/index.m3u8']))
    expect(result.current.error).toBeNull()
  })
})
