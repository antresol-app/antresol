// «Смотреть вместе» in «Настройки сервера → Внешние сервисы» (admin): whether the voice service is found, and how to
// turn the feature on (the compose block with this server's key, the ports, the address for the server). It is the only
// place the setup is shown; it works while the feature is off, which is how the feature gets turned on.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { TogetherConfig } from '../../../api/types'
import { TogetherSection } from '../TogetherSettings'
import { renderSettings } from './settingsHarness'

const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
const BLOCK = '  together-voice:\n    image: livekit/livekit-server:v1.14.1\n  VAULT_TOGETHER_RTC_URL: http://host.docker.internal:7880'

function serve(config: TogetherConfig | Response) {
  const calls: string[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      calls.push(url)
      if (url.endsWith('/api/me/together/config')) return config instanceof Response ? config : json(config)
      if (url.endsWith('/api/settings/external')) return json({ services: [], chosen: true, notice: false })
      if (url.endsWith('/api/settings')) return json({ quality: 1080, voice: 'dub', remoteQuality: '1080', remoteMusic: 'high', autoSubtitles: true, subtitleLangs: ['ru', 'en'], subtitlesAvailable: false })
      return json({})
    }),
  )
  return calls
}

afterEach(() => vi.unstubAllGlobals())

describe('«Смотреть вместе» in the server settings', () => {
  it('says the voice service is found, and still shows the block', async () => {
    serve({ available: true, admin: { block: BLOCK, reason: '' } })
    render(<TogetherSection />)
    const row = await screen.findByRole('button', { name: /Голосовой сервис/ })
    expect(within(row).getByText('Найден')).toBeInTheDocument()
    await userEvent.click(row)
    const sheet = await screen.findByRole('dialog')
    expect(within(sheet).getByText(/VAULT_TOGETHER_RTC_URL: http:\/\/host.docker.internal:7880/)).toBeInTheDocument()
  })

  it('on a server without it says not found and how to turn it on: the block, the address and the ports', async () => {
    serve({ available: false, admin: { block: BLOCK, reason: 'Голосовой сервис выключен' } })
    render(<TogetherSection />)
    const row = await screen.findByRole('button', { name: /Голосовой сервис/ })
    expect(within(row).getByText('Не найден')).toBeInTheDocument()
    await userEvent.click(row)
    const sheet = await screen.findByRole('dialog')
    expect(within(sheet).getByText(/livekit\/livekit-server:v1\.14\.1/)).toBeInTheDocument()
    expect(within(sheet).getByText(/7881/)).toBeInTheDocument()
    expect(within(sheet).getByText(/7882/)).toBeInTheDocument()
    expect(within(sheet).getByText(/VAULT_TOGETHER_RTC_URL/, { selector: ':not(pre)' })).toBeInTheDocument()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Закрыть' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('says why it was not found when the address is set and nothing answers', async () => {
    serve({ available: false, admin: { block: BLOCK, reason: 'Голосовой сервис не отвечает' } })
    render(<TogetherSection />)
    expect(await screen.findByText('Голосовой сервис не отвечает')).toBeInTheDocument()
  })

  it('shows nothing to a server that has no such route or says no', async () => {
    const calls = serve(json({ error: 'not found' }, 404))
    render(<TogetherSection />)
    await waitFor(() => expect(calls.some((u) => u.endsWith('/api/me/together/config'))).toBe(true))
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByText('Смотреть вместе')).toBeNull()
  })

  it('shows nothing when the answer holds no setup for this profile', async () => {
    serve({ available: true })
    render(<TogetherSection />)
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByText('Смотреть вместе')).toBeNull()
  })

  it('is on the screen of the external services, and only there', async () => {
    serve({ available: false, admin: { block: BLOCK, reason: 'Голосовой сервис выключен' } })
    renderSettings('external')
    expect(await screen.findByRole('heading', { name: 'Внешние сервисы', level: 2 })).toBeInTheDocument()
    expect(await screen.findByText('Смотреть вместе')).toBeInTheDocument()
  })

  it('is not on the other screens', async () => {
    const calls = serve({ available: false, admin: { block: BLOCK, reason: 'Голосовой сервис выключен' } })
    renderSettings('address')
    expect(await screen.findByRole('heading', { name: 'Адрес сервера', level: 2 })).toBeInTheDocument()
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByText('Смотреть вместе')).toBeNull()
    expect(calls.some((u) => u.endsWith('/api/me/together/config'))).toBe(false)
  })
})
