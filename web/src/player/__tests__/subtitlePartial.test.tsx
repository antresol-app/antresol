import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import type { MediaFile, PlaybackPrefs, SubTrack, TrackPrefs } from '../../api/types'
import { session } from '../../state/session'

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
import { isPartialSub, subRetryMs } from '../timeline'

const mom = { id: 2, name: 'Мама', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: false, maxRating: null }
const json = (b: unknown, status = 200) => new Response(b === undefined ? null : JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
const rus: SubTrack = { index: 6, codec: 'subrip', lang: 'rus', title: '', forced: false, default: false, external: false, burnIn: false, url: '/api/subs/5/6.vtt' }
const file: MediaFile = { id: 5, name: 'e02.mkv', size: 1, durationMs: 60000, audio: [], subs: [] }
const prefs: PlaybackPrefs = { audioLangs: ['ru'], subMode: 'off', subLangs: [], subSize: 'xl', subBackground: 'solid', custom: true }
const tracks: TrackPrefs = { prefs, series: { audio: null, subtitle: { lang: 'rus', title: '' }, subtitlesOff: false }, offsets: {} }
const vtt = (text: string) => `WEBVTT\n\n00:00.000 --> 00:30.000\n${text}\n`

describe('subtitle answers the server marks partial', () => {
  it('reads the marker and Retry-After', () => {
    const r = (h: Record<string, string>) => ({ headers: new Headers(h) })
    expect(isPartialSub(r({ 'X-Vault-Partial': '1' }))).toBe(true)
    expect(isPartialSub(r({}))).toBe(false)
    expect(subRetryMs(r({ 'Retry-After': '5' }))).toBe(5000)
    expect(subRetryMs(r({ 'Retry-After': '0' }))).toBe(3000)
    expect(subRetryMs(r({ 'Retry-After': '900' }))).toBe(30000)
    expect(subRetryMs(r({}))).toBe(3000)
  })
})

describe('VideoPlayer: subtitles of a file that is still being extracted', () => {
  let asked: number
  const answers: Response[] = []

  beforeEach(() => {
    session.reset()
    localStorage.clear()
    asked = 0
    answers.length = 0
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/login')) return json(mom)
        if (url.endsWith('.vtt')) {
          asked++
          return answers.shift() ?? new Response(vtt('Готово'), { status: 200 })
        }
        return json({})
      }),
    )
  })
  afterEach(() => vi.unstubAllGlobals())

  const play = async () => {
    await session.login(2)
    const start = vi.fn(async () => ({ mode: 'direct', url: '/api/stream/5', startSec: 0, durationMs: 60000, audioIndex: 0, audio: [], subtitles: [rus] }))
    render(<VideoPlayer itemId={9} title="Тегеран" parts={[file]} startSec={0} onClose={() => {}} start={start as never} tracks={tracks} />)
    await waitFor(() => expect(start).toHaveBeenCalled())
  }

  it('asks again after a partial answer, until it is whole', async () => {
    answers.push(new Response(vtt('Пока часть'), { status: 200, headers: { 'X-Vault-Partial': '1', 'Retry-After': '1' } }))
    answers.push(new Response(vtt('Ещё часть'), { status: 200, headers: { 'X-Vault-Partial': '1', 'Retry-After': '1' } }))
    await play()
    expect(await screen.findByText('Пока часть')).toBeInTheDocument()
    expect(await screen.findByText('Ещё часть', {}, { timeout: 3000 })).toBeInTheDocument()
    expect(await screen.findByText('Готово', {}, { timeout: 3000 })).toBeInTheDocument()
    // whole: no more asking
    await new Promise((r) => setTimeout(r, 1500))
    expect(asked).toBe(3)
  })

  it('keeps the cues it has when a later ask fails', async () => {
    answers.push(new Response(vtt('Пока часть'), { status: 200, headers: { 'X-Vault-Partial': '1', 'Retry-After': '1' } }))
    answers.push(Response.error())
    await play()
    expect(await screen.findByText('Пока часть')).toBeInTheDocument()
    await waitFor(() => expect(asked).toBeGreaterThanOrEqual(2), { timeout: 3000 })
    expect(screen.getByText('Пока часть')).toBeInTheDocument()
  })

  it('a 503 is asked again too', async () => {
    answers.push(new Response('{"error":"busy"}', { status: 503, headers: { 'Retry-After': '1' } }))
    await play()
    expect(await screen.findByText('Готово', {}, { timeout: 3000 })).toBeInTheDocument()
    expect(asked).toBe(2)
  })
})
