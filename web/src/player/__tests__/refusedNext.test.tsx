import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { MediaFile, PlaySegment } from '../../api/types'

// «Смотреть вместе» refuses the next episode: this player stays, and its position is still saved.
const announce = vi.hoisted(() => vi.fn())
vi.mock('../../together/useTogether', async (orig) => {
  const real = await orig<typeof import('../../together/useTogether')>()
  return { useTogether: (...a: Parameters<typeof real.useTogether>) => ({ ...real.useTogether(...a), announceItem: announce }) }
})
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

import { VideoPlayer, type UpNext } from '../VideoPlayer'

const DUR = 1300
const json = (b: unknown, status = 200) => new Response(b === undefined ? null : JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

async function player(segments: PlaySegment[], opts: { next?: UpNext; onClose?: () => void; duration?: number } = {}) {
  const duration = opts.duration ?? DUR
  const start = vi.fn(async () => ({ mode: 'direct', url: '/api/stream/5', startSec: 0, durationMs: duration * 1000, audioIndex: 0, audio: [], subtitles: [], segments }))
  render(
    <VideoPlayer
      itemId={9}
      title="Офис"
      parts={[{ id: 5, name: 'office.mkv', durationMs: duration * 1000 } as MediaFile]}
      startSec={0}
      next={opts.next}
      onClose={opts.onClose ?? (() => {})}
      start={start as never}
    />,
  )
  await waitFor(() => expect(start).toHaveBeenCalled())
  const video = screen.getByTestId('player').querySelector('video')!
  // jsdom keeps no playback position: one the test moves
  let at = 0
  Object.defineProperty(video, 'currentTime', { configurable: true, get: () => at, set: (v: number) => void (at = v) })
  await act(async () => {
    fireEvent.play(video)
    fireEvent.playing(video)
  })
  const to = async (t: number) => {
    at = t
    await act(async () => {
      fireEvent.timeUpdate(video)
    })
  }
  return { video, to, now: () => at }
}

const saves: { positionMs: number; finished?: boolean }[] = []

describe('VideoPlayer: a refused next episode', () => {
  beforeEach(() => {
    localStorage.clear()
    saves.length = 0
    announce.mockReset()
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input).startsWith('/api/progress/')) saves.push(JSON.parse(String(init?.body)) as { positionMs: number })
        return json(undefined, 204)
      }),
    )
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  const next = (play: () => void) => ({ next: { id: 10, code: 'С1, Э2', title: 'Вторая', play } })
  const credits: PlaySegment[] = [{ kind: 'credits', startSec: 1250, endSec: DUR }]

  it('keeps saving the position, and the next one can be asked again', async () => {
    announce.mockResolvedValue({ go: false, reason: 'Нельзя' })
    const play = vi.fn()
    const p = await player(credits, next(play))
    await p.to(1251)
    fireEvent.click(screen.getByRole('button', { name: 'Следующая серия' }))
    await waitFor(() => expect(saves.length).toBeGreaterThan(0))
    expect(play).not.toHaveBeenCalled()
    expect(saves.some((s) => s.positionMs === DUR * 1000)).toBe(false)
    // back and on: saved as usual
    await p.to(300)
    await act(async () => void window.dispatchEvent(new Event('pagehide')))
    expect(saves.at(-1)!.positionMs).toBe(300_000)
    announce.mockResolvedValue({ go: true })
    await p.to(1251)
    fireEvent.click(screen.getByRole('button', { name: 'Следующая серия' }))
    await waitFor(() => expect(play).toHaveBeenCalledTimes(1))
    expect(saves.at(-1)!.positionMs).toBe(DUR * 1000)
  })
})
