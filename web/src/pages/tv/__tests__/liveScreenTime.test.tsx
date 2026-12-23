// A kid's screen time in the live player: at the end the film player's stop
// card comes up and the channel's stream is let go.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router'

const hlsLog: { loaded: string[]; instances: FakeHlsType[] } = { loaded: [], instances: [] }
type FakeHlsType = { fire: (event: string, data: unknown) => void; currentLevel: number; levels: { height: number; bitrate: number }[] }

vi.mock('hls.js', () => {
  class FakeHls {
    static Events = { ERROR: 'hlsError', MANIFEST_PARSED: 'hlsManifestParsed', LEVEL_SWITCHED: 'hlsLevelSwitched', AUDIO_TRACKS_UPDATED: 'hlsAudioTracksUpdated', SUBTITLE_TRACKS_UPDATED: 'hlsSubtitleTracksUpdated' }
    static ErrorTypes = { NETWORK_ERROR: 'networkError', MEDIA_ERROR: 'mediaError' }
    static isSupported = () => true
    audioTracks = [
      { name: 'English', lang: 'en' },
      { name: 'Français', lang: 'fr' },
    ]
    subtitleTracks = [{ name: 'English', lang: 'en' }]
    audioTrack = 0
    subtitleTrack = -1
    levels = [
      { height: 720, bitrate: 3_000_000 },
      { height: 1080, bitrate: 6_000_000 },
    ]
    currentLevel = -1
    get autoLevelEnabled() {
      return this.currentLevel < 0
    }
    subtitleDisplay = false
    handlers: Record<string, ((e: string, d: unknown) => void)[]> = {}
    constructor() {
      hlsLog.instances.push(this)
    }
    on(e: string, f: (e: string, d: unknown) => void) {
      ;(this.handlers[e] ??= []).push(f)
    }
    fire(e: string, d: unknown) {
      for (const f of this.handlers[e] ?? []) f(e, d)
    }
    loadSource(u: string) {
      hlsLog.loaded.push(u)
    }
    stopLoad() {}
    attachMedia() {}
    recoverMediaError() {}
    destroy() {}
  }
  return { default: FakeHls }
})

import { session } from '../../../state/session'
import { LivePlayer } from '../LivePlayer'

const json = (body: unknown, status = 200) => Promise.resolve(new Response(body === null ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }))
let allowed = true

beforeEach(() => {
  hlsLog.loaded = []
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockImplementation(() => Promise.resolve())
  vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
  vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockReturnValue('')
  vi.spyOn(globalThis, 'fetch').mockImplementation((input: RequestInfo | URL) => {
    const url = String(input)
    if (url.endsWith('/api/login')) return json({ id: 3, name: 'Вася', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: true, maxRating: '6+' })
    if (url.endsWith('/api/me/screen-time')) {
      const video = allowed ? { allowed: true, remainingSec: null } : { allowed: false, remainingSec: 0, message: 'На сегодня всё' }
      return json({ limited: true, video })
    }
    if (url.startsWith('/api/channels?')) return json({ channels: [{ id: 1, number: 1, name: 'Свой 1', category: 'Кино' }], canManage: false })
    if (/^\/api\/channels\/\d+\/guide/.test(url)) return json({ programs: [] })
    return json(null, 204)
  })
})
afterEach(() => {
  vi.restoreAllMocks()
  session.reset()
})

const open = () =>
  render(
    <MemoryRouter initialEntries={['/tv/1']}>
      <Routes>
        <Route path="/tv/:id" element={<LivePlayer />} />
      </Routes>
    </MemoryRouter>,
  )

describe('a kid’s screen time on a live channel', () => {
  it('time over: the stop card, and no stream is asked for', async () => {
    allowed = false
    await session.login(3)
    open()
    expect(await screen.findByRole('alert')).toHaveTextContent('На сегодня всё')
    expect(screen.queryByRole('status', { name: /запуска/i })).toBeNull()
  })

  it('with time left: the channel plays and no card', async () => {
    allowed = true
    await session.login(3)
    open()
    await waitFor(() => expect(hlsLog.loaded).toEqual(['/api/channels/live/1/index.m3u8']))
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
