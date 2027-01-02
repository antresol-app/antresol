import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { MediaFile, PlaySegment } from '../../api/types'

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
  // playing on from where it is to t: small steps, as «timeupdate» comes
  const playTo = async (t: number) => {
    while (at < t) await to(Math.min(t, at + 0.25))
  }
  return { video, to, playTo, now: () => at }
}

/** The pill's fill, as drawn. */
const fillOf = (name: string) => screen.getByRole('button', { name }).style.getPropertyValue('--fill')

/** The profile's «Пропускать сам», as GET /api/me/playback-prefs answers it. */
function profileSkips(autoSkip: { recap?: boolean; intro?: boolean; credits?: boolean }) {
  const prefs = { audioLangs: ['ru'], subMode: 'off', subLangs: [], subSize: 'm', subBackground: 'translucent', custom: false, autoSkip: { recap: false, intro: false, credits: false, ...autoSkip } }
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => (String(input).includes('/playback-prefs') ? json(prefs) : json(undefined, 204))))
}

describe('VideoPlayer: skip segments', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.stubGlobal('fetch', vi.fn(async () => json(undefined, 204)))
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('offers «Пропустить вступление» inside the intro and seeks to its end', async () => {
    const p = await player([{ kind: 'intro', startSec: 60, endSec: 100 }])
    await p.to(30)
    expect(screen.queryByRole('button', { name: 'Пропустить вступление' })).toBeNull()
    await p.to(61)
    fireEvent.click(screen.getByRole('button', { name: 'Пропустить вступление' }))
    expect(p.now()).toBe(100)
    await p.to(100)
    expect(screen.queryByRole('button', { name: 'Пропустить вступление' })).toBeNull()
  })

  it('skips with Enter while the pill shows, and leaves Enter alone otherwise', async () => {
    const p = await player([{ kind: 'recap', startSec: 0, endSec: 45 }])
    await p.to(5)
    expect(screen.getByRole('button', { name: 'Пропустить пересказ' })).toBeInTheDocument()
    fireEvent.keyDown(window, { code: 'KeyS' })
    expect(p.now()).toBe(45)
    await p.to(50)
    fireEvent.keyDown(window, { code: 'KeyS' })
    expect(p.now()).toBe(50)
  })

  it('ignores segments under 3 s', async () => {
    const p = await player([{ kind: 'intro', startSec: 60, endSec: 62 }])
    await p.to(61)
    expect(screen.queryByRole('button', { name: 'Пропустить вступление' })).toBeNull()
  })

  it('«Пропускать сам»: the pill shows and fills over 2 s of playing, then the jump and its note', async () => {
    profileSkips({ intro: true })
    const p = await player([{ kind: 'intro', startSec: 60, endSec: 100 }])
    await p.to(60)
    // at once: the pill, nothing skipped yet
    expect(screen.getByRole('button', { name: 'Пропустить вступление' })).toHaveAttribute('data-countdown')
    expect(p.now()).toBe(60)
    expect(screen.queryByRole('status')).toBeNull()
    await p.playTo(61)
    expect(fillOf('Пропустить вступление')).toBe('50%')
    expect(p.now()).toBe(61)
    await p.playTo(61.75)
    expect(p.now()).toBe(61.75)
    await p.to(62)
    expect(p.now()).toBe(100)
    await p.to(100)
    expect(screen.getByRole('status')).toHaveTextContent('Вступление пропущено')
    fireEvent.click(screen.getByRole('button', { name: 'Вернуть' }))
    expect(p.now()).toBe(60)
    // taken back: it plays (the pill is there, no fill, no second skip)
    await p.playTo(65)
    expect(p.now()).toBe(65)
    expect(screen.getByRole('button', { name: 'Пропустить вступление' })).not.toHaveAttribute('data-countdown')
  })

  it('«Пропускать сам»: the pill jumps at once, and that segment is not skipped again', async () => {
    profileSkips({ intro: true })
    const p = await player([{ kind: 'intro', startSec: 60, endSec: 100 }])
    await p.to(60)
    fireEvent.click(screen.getByRole('button', { name: 'Пропустить вступление' }))
    expect(p.now()).toBe(100)
    await p.to(100)
    // no note: the viewer skipped it
    expect(screen.queryByRole('status')).toBeNull()
    await p.to(70)
    await p.playTo(75)
    expect(p.now()).toBe(75)
  })

  it('«Пропускать сам»: a pause stops the fill', async () => {
    profileSkips({ intro: true })
    const p = await player([{ kind: 'intro', startSec: 60, endSec: 100 }])
    await p.to(60)
    await p.playTo(61)
    await act(async () => {
      fireEvent.pause(p.video)
    })
    // a seek while paused is not playing
    await p.to(62)
    await p.to(63.5)
    expect(p.now()).toBe(63.5)
    expect(fillOf('Пропустить вступление')).toBe('50%')
    await act(async () => {
      fireEvent.play(p.video)
      fireEvent.playing(p.video)
    })
    await p.playTo(64.5)
    expect(p.now()).toBe(100)
  })

  it('«Пропускать сам»: a seek out of the segment cancels it; coming back starts over', async () => {
    profileSkips({ intro: true })
    const p = await player([{ kind: 'intro', startSec: 60, endSec: 100 }])
    await p.to(60)
    await p.playTo(61.5)
    await p.to(30)
    expect(screen.queryByRole('button', { name: 'Пропустить вступление' })).toBeNull()
    await p.playTo(31)
    expect(p.now()).toBe(31)
    await p.to(60)
    expect(fillOf('Пропустить вступление')).toBe('0%')
    await p.playTo(61.75)
    expect(p.now()).toBe(61.75)
    await p.to(62)
    expect(p.now()).toBe(100)
  })

  it('«Пропускать сам»: a seek inside the segment is not playing time', async () => {
    profileSkips({ intro: true })
    const p = await player([{ kind: 'intro', startSec: 60, endSec: 100 }])
    await p.to(60)
    await p.playTo(60.5)
    await p.to(80)
    expect(p.now()).toBe(80)
    expect(fillOf('Пропустить вступление')).toBe('25%')
    await p.playTo(81.25)
    expect(p.now()).toBe(81.25)
    await p.to(81.5)
    expect(p.now()).toBe(100)
  })

  it('«Следующая серия» fills over 10 s at the credits, then plays the next episode', async () => {
    const play = vi.fn()
    const p = await player([{ kind: 'credits', startSec: 1250, endSec: DUR }], { next: { code: 'С1, Э2', title: 'Вторая', play } })
    await p.to(1251)
    expect(screen.getByRole('button', { name: 'Следующая серия' })).toBeInTheDocument()
    // the old card of the last 30 s is not shown with the credits known
    expect(screen.queryByRole('complementary', { name: 'Следующая серия' })).toBeNull()
    await p.to(1256)
    expect(play).not.toHaveBeenCalled()
    await p.to(1261.5)
    await waitFor(() => expect(play).toHaveBeenCalledTimes(1))
  })

  it('«Смотреть титры» dismisses it', async () => {
    const play = vi.fn()
    const p = await player([{ kind: 'credits', startSec: 1250, endSec: DUR }], { next: { code: 'С1, Э2', title: 'Вторая', play } })
    await p.to(1251)
    fireEvent.click(screen.getByRole('button', { name: 'Смотреть титры' }))
    await p.to(1270)
    expect(screen.queryByRole('button', { name: 'Следующая серия' })).toBeNull()
    expect(play).not.toHaveBeenCalled()
  })

  it('a scene after the credits: the button only, no autoplay', async () => {
    const play = vi.fn()
    const p = await player([{ kind: 'credits', startSec: 1200, endSec: 1250 }], { next: { code: 'С1, Э2', title: 'Вторая', play } })
    await p.to(1201)
    await p.to(1230)
    expect(play).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Следующая серия' }))
    await waitFor(() => expect(play).toHaveBeenCalledTimes(1))
  })

  it('the last episode: «Пропустить титры» ends it', async () => {
    const onClose = vi.fn()
    const p = await player([{ kind: 'credits', startSec: 1250, endSec: DUR }], { onClose })
    await p.to(1251)
    fireEvent.click(screen.getByRole('button', { name: 'Пропустить титры' }))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  it('after «Смотреть титры» the card of the last 30 s comes back (the end still plays the next one)', async () => {
    const p = await player([{ kind: 'credits', startSec: 1250, endSec: DUR }], { next: { code: 'С1, Э2', title: 'Вторая', play: () => {} } })
    await p.to(1251)
    expect(screen.queryByRole('complementary', { name: 'Следующая серия' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Смотреть титры' }))
    await p.to(1280)
    expect(screen.getByRole('complementary', { name: 'Следующая серия' })).toBeInTheDocument()
  })

  it('a scene after the credits shows the card of the last 30 s', async () => {
    const p = await player([{ kind: 'credits', startSec: 1200, endSec: 1240 }], { next: { code: 'С1, Э2', title: 'Вторая', play: () => {} } })
    await p.to(1285)
    expect(screen.getByRole('complementary', { name: 'Следующая серия' })).toBeInTheDocument()
  })

  it('«Пропускать сам · Титры»: «Следующая серия» fills over 2 s, then plays it', async () => {
    profileSkips({ credits: true })
    const play = vi.fn()
    const p = await player([{ kind: 'credits', startSec: 1250, endSec: DUR }], { next: { code: 'С1, Э2', title: 'Вторая', play } })
    await p.to(1250)
    expect(screen.getByRole('button', { name: 'Следующая серия' })).toHaveAttribute('data-countdown')
    await p.playTo(1251)
    expect(fillOf('Следующая серия')).toBe('50%')
    expect(play).not.toHaveBeenCalled()
    await p.playTo(1252)
    await waitFor(() => expect(play).toHaveBeenCalledTimes(1))
    await p.playTo(1261)
    expect(play).toHaveBeenCalledTimes(1)
  })

  it('«Пропускать сам · Титры»: «Смотреть титры» still cancels', async () => {
    profileSkips({ credits: true })
    const play = vi.fn()
    const p = await player([{ kind: 'credits', startSec: 1250, endSec: DUR }], { next: { code: 'С1, Э2', title: 'Вторая', play } })
    await p.to(1250)
    fireEvent.click(screen.getByRole('button', { name: 'Смотреть титры' }))
    await p.playTo(1265)
    expect(play).not.toHaveBeenCalled()
  })

  it('«Пропускать сам · Титры»: the last episode\'s «Пропустить титры» fills over 2 s, then ends it', async () => {
    profileSkips({ credits: true })
    const onClose = vi.fn()
    const p = await player([{ kind: 'credits', startSec: 1250, endSec: DUR }], { onClose })
    await p.to(1250)
    expect(screen.getByRole('button', { name: 'Пропустить титры' })).toHaveAttribute('data-countdown')
    await p.playTo(1251.75)
    expect(onClose).not.toHaveBeenCalled()
    await p.playTo(1252)
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  it('a note after an automatic skip leaves the next pill on screen', async () => {
    profileSkips({ recap: true })
    const p = await player([
      { kind: 'recap', startSec: 0, endSec: 40 },
      { kind: 'intro', startSec: 40, endSec: 80 },
    ])
    await p.playTo(2)
    expect(p.now()).toBe(40)
    await p.to(40.5)
    expect(screen.getByRole('status')).toHaveTextContent('Пересказ пропущен')
    expect(screen.getByRole('button', { name: 'Пропустить вступление' })).toBeInTheDocument()
    // the pill takes the key
    fireEvent.keyDown(window, { code: 'KeyS' })
    expect(p.now()).toBe(80)
  })

  it('without credits the card of the last 30 s stays', async () => {
    const p = await player([], { next: { code: 'С1, Э2', title: 'Вторая', play: () => {} } })
    await p.to(DUR - 20)
    expect(screen.getByRole('complementary', { name: 'Следующая серия' })).toBeInTheDocument()
  })
})
