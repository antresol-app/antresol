// «Продолжить на TV» in the video player: the button is there only while a TV
// of the house can be sent to; one TV gets the place at once, several are
// chosen from a menu (the last used first); the video pauses once sent and a
// refusal says why, without pausing.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { MediaFile, SendTarget } from '../../api/types'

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

import { VideoPlayer, type VideoPlayerProps } from '../VideoPlayer'

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { 'Content-Type': 'application/json' } })

const target = (over: Partial<SendTarget> & { deviceKey: string; name: string }): SendTarget => ({
  model: 'Android TV',
  platform: 'androidtv',
  profile: { id: 2, name: 'Мама', avatar: 'grad-1' },
  lastSeen: '2026-12-06T10:00:00Z',
  lastUsed: null,
  ...over,
})
const PROJECTOR = target({ deviceKey: 'k-proj', name: 'Проектор' })
const LIVING = target({ deviceKey: 'k-living', name: 'Гостиная' })
const KITCHEN = target({ deviceKey: 'k-kitchen', name: 'Кухня' })

/** What the server says to GET /api/sendto/targets (a status: an error). */
let targets: () => Response
/** What it says to POST /api/sendto. */
let sent: (body: Record<string, unknown>) => Response | Promise<Response>
let posts: Record<string, unknown>[] = []
let targetCalls = 0
let pause: ReturnType<typeof vi.spyOn>

beforeEach(() => {
  posts = []
  targetCalls = 0
  pausesBefore = 0
  targets = () => json({ targets: [PROJECTOR] })
  sent = () => json({ id: 1, deviceName: 'Проектор', expiresAt: '2026-12-06T10:30:00Z' })
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockImplementation(() => Promise.resolve())
  pause = vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/sendto/targets')) {
        targetCalls++
        return targets()
      }
      if (url.endsWith('/api/sendto') && init?.method === 'POST') {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>
        posts.push(body)
        return sent(body)
      }
      return json({})
    }),
  )
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const BUTTON = { name: 'Продолжить на TV' }

/** The button once the player has settled (what pauses from here on is the send's). */
async function sendButton() {
  const b = await screen.findByRole('button', BUTTON)
  await act(async () => {})
  pausesBefore = pause.mock.calls.length
  return b
}

function mount(props: Partial<VideoPlayerProps> = {}) {
  const start = vi.fn(async () => ({ mode: 'direct', url: '/api/stream/5?x=1', startSec: 0, durationMs: 6_000_000, audioIndex: 0, audio: [], subtitles: [] }))
  const r = render(
    <VideoPlayer
      itemId={9}
      title="Дюна"
      parts={[{ id: 5, name: 'dune.mkv', durationMs: 6_000_000 } as MediaFile]}
      startSec={120}
      onClose={() => {}}
      start={start as never}
      sendTo={{ item: { id: 9 } }}
      {...props}
    />,
  )
  return { ...r, start }
}

/** The engine pauses the element itself while it starts: only the calls made after this count. */
let pausesBefore = 0
const pausedSince = () => pause.mock.calls.length - pausesBefore

/** The targets were asked for and the answer is on screen. */
async function settled() {
  await waitFor(() => expect(targetCalls).toBeGreaterThan(0))
  await act(async () => {})
}

describe('«Продолжить на TV»: when the button is there', () => {
  it('without TVs there is no button', async () => {
    targets = () => json({ targets: [] })
    mount()
    await settled()
    expect(screen.queryByRole('button', BUTTON)).not.toBeInTheDocument()
  })

  it('an older server (404) has no button and nothing is shown of it', async () => {
    targets = () => json({ error: 'Не найдено' }, 404)
    mount()
    await settled()
    expect(screen.queryByRole('button', BUTTON)).not.toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('a failing server has no button either', async () => {
    targets = () => json({ error: 'Что-то пошло не так' }, 500)
    mount()
    await settled()
    expect(screen.queryByRole('button', BUTTON)).not.toBeInTheDocument()
  })

  it('a player with nothing to send asks for no TVs and shows no button', async () => {
    mount({ sendTo: undefined })
    await new Promise((r) => setTimeout(r, 30))
    expect(targetCalls).toBe(0)
    expect(screen.queryByRole('button', BUTTON)).not.toBeInTheDocument()
  })

  it('draws the sendTV icon: the screen, its stand and the arrow, 1.8 thick', async () => {
    mount()
    const button = await screen.findByRole('button', BUTTON)
    const svg = button.querySelector('svg[data-icon="sendTV"]')!
    expect(svg).toBeTruthy()
    expect(svg).toHaveAttribute('viewBox', '0 0 24 24')
    const rect = svg.querySelector('rect')!
    expect(['x', 'y', 'width', 'height', 'rx'].map((a) => rect.getAttribute(a))).toEqual(['2.5', '4', '19', '13', '2'])
    const d = [...svg.querySelectorAll('path')].map((p) => p.getAttribute('d')).join(' ')
    expect(d).toContain('M8 21h8')
    expect(d).toContain('M9 10.5h6')
    expect(d).toContain('M12.5 8l2.5 2.5-2.5 2.5')
    for (const el of svg.querySelectorAll('rect, path')) expect(el).toHaveAttribute('stroke-width', '1.8')
  })
})

describe('«Продолжить на TV»: one TV', () => {
  it('a tap sends the place at once, pauses the video and says where it went', async () => {
    const user = userEvent.setup()
    mount()
    await user.click(await sendButton())
    await waitFor(() => expect(posts).toHaveLength(1))
    expect(posts[0]).toEqual({ deviceKey: 'k-proj', item: { id: 9 }, positionMs: 120_000 })
    expect(await screen.findByText('Отправлено на Проектор')).toBeInTheDocument()
    expect(pausedSince()).toBeGreaterThan(0)
  })

  it('the confirmation shows over the video, inside the player (full screen has nothing outside it)', async () => {
    const user = userEvent.setup()
    mount()
    await user.click(await sendButton())
    const note = await screen.findByText('Отправлено на Проектор')
    expect(screen.getByTestId('player')).toContainElement(note)
  })

  it('says the name the server gave the TV', async () => {
    const user = userEvent.setup()
    sent = () => json({ id: 1, deviceName: 'Проектор (зал)', expiresAt: '2026-12-06T10:30:00Z' })
    mount()
    await user.click(await sendButton())
    expect(await screen.findByText('Отправлено на Проектор (зал)')).toBeInTheDocument()
  })

  it('a title of an addon is sent as it is (online), with the place', async () => {
    const user = userEvent.setup()
    const online = { addon: 'demo', way: 'main', kind: 'movie' as const, tmdbId: 603, ref: 'r-1', title: 'Матрица' }
    mount({ itemId: 0, sendTo: { online } })
    await user.click(await sendButton())
    await waitFor(() => expect(posts).toHaveLength(1))
    expect(posts[0]).toEqual({ deviceKey: 'k-proj', online, positionMs: 120_000 })
    expect(await screen.findByText('Отправлено на Проектор')).toBeInTheDocument()
  })

  it('a second tap while the first is on its way sends nothing more', async () => {
    const user = userEvent.setup()
    let release: (r: Response) => void = () => {}
    sent = () => new Promise<Response>((r) => (release = r))
    mount()
    const button = await sendButton()
    await user.click(button)
    await waitFor(() => expect(posts).toHaveLength(1))
    await user.click(button)
    expect(posts).toHaveLength(1)
    await act(async () => release(json({ id: 1, deviceName: 'Проектор', expiresAt: '2026-12-06T10:30:00Z' })))
    expect(await screen.findByText('Отправлено на Проектор')).toBeInTheDocument()
  })
})

describe('«Продолжить на TV»: a refusal', () => {
  it('shows the reason the server gave and leaves the video playing', async () => {
    const user = userEvent.setup()
    sent = () => json({ error: 'На «Проектор» нельзя: не подходит по возрасту' }, 403)
    mount()
    await user.click(await sendButton())
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('На «Проектор» нельзя: не подходит по возрасту')
    expect(pausedSince()).toBe(0)
    // the button works again
    expect(screen.getByRole('button', BUTTON)).toBeEnabled()
  })

  it('a failure with no answer says so, and the video plays on', async () => {
    const user = userEvent.setup()
    sent = () => Promise.reject(new TypeError('offline'))
    mount()
    await user.click(await sendButton())
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(pausedSince()).toBe(0)
  })
})

describe('«Продолжить на TV»: several TVs', () => {
  it('opens a menu of the TVs by name, the last used first', async () => {
    const user = userEvent.setup()
    targets = () =>
      json({
        targets: [
          { ...LIVING, lastUsed: null, lastSeen: '2026-12-06T09:00:00Z' },
          { ...PROJECTOR, lastUsed: '2026-12-05T20:00:00Z' },
          { ...KITCHEN, lastUsed: '2026-12-01T20:00:00Z' },
        ],
      })
    mount()
    await user.click(await sendButton())
    expect(posts).toHaveLength(0) // a choice first
    const menu = await screen.findByRole('menu', { name: 'Куда отправить' })
    expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Проектор', 'Кухня', 'Гостиная'])
  })

  it('a pick sends to that TV, closes the menu, pauses and confirms', async () => {
    const user = userEvent.setup()
    targets = () => json({ targets: [PROJECTOR, LIVING] })
    sent = (b) => json({ id: 2, deviceName: b.deviceKey === 'k-living' ? 'Гостиная' : 'Проектор', expiresAt: '2026-12-06T10:30:00Z' })
    mount()
    await user.click(await sendButton())
    await user.click(await screen.findByRole('menuitem', { name: 'Гостиная' }))
    await waitFor(() => expect(posts).toHaveLength(1))
    expect(posts[0]).toEqual({ deviceKey: 'k-living', item: { id: 9 }, positionMs: 120_000 })
    expect(await screen.findByText('Отправлено на Гостиная')).toBeInTheDocument()
    expect(pausedSince()).toBeGreaterThan(0)
    await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument())
  })

  it('the TV just sent to moves to the top of the list', async () => {
    const user = userEvent.setup()
    targets = () => json({ targets: [PROJECTOR, LIVING] })
    sent = () => json({ id: 2, deviceName: 'Гостиная', expiresAt: '2026-12-06T10:30:00Z' })
    mount()
    await user.click(await sendButton())
    await user.click(await screen.findByRole('menuitem', { name: 'Гостиная' }))
    await screen.findByText('Отправлено на Гостиная')
    await user.click(screen.getByRole('button', BUTTON))
    const menu = await screen.findByRole('menu', { name: 'Куда отправить' })
    expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Гостиная', 'Проектор'])
  })

  it('a refusal from a pick shows its reason and does not pause', async () => {
    const user = userEvent.setup()
    targets = () => json({ targets: [PROJECTOR, LIVING] })
    sent = () => json({ error: 'На «Гостиная» нельзя: детский профиль' }, 403)
    mount()
    await user.click(await sendButton())
    await user.click(await screen.findByRole('menuitem', { name: 'Гостиная' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('На «Гостиная» нельзя: детский профиль')
    expect(pausedSince()).toBe(0)
  })
})
