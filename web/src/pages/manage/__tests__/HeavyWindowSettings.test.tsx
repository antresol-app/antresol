// «Настройки сервера → Тяжёлые задачи»: when the old library is processed —
// whenever nobody watches (the default) or only in set hours, in the server's
// time zone. A change is saved to /api/settings/heavy at once; a failed save
// says so and shows what the server holds.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { HeavySettings } from '../../../api/heavy'
import type { Settings as Values } from '../../../api/types'
import { HeavyWindowSection } from '../HeavyWindowSettings'
import { MANAGE_SECTIONS } from '../Manage'
import { json, stubFetch, type Call } from './optimizeFixtures'
import { renderSettings } from './settingsHarness'

afterEach(() => vi.unstubAllGlobals())

const NIGHT = { days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '07:00' }
const settings = (patch: Partial<HeavySettings> = {}): HeavySettings => ({
  schedule: { mode: 'now', windows: [] },
  timeZone: 'Europe/Dublin',
  utcOffset: 'UTC+0',
  ...patch,
})

/** The server: it keeps what is saved, unless `refuse` says the save fails. */
function mount(initial = settings(), refuse = false) {
  let held = initial
  const calls = stubFetch((c) => {
    if (c.path !== '/api/settings/heavy') return undefined
    if (c.method === 'GET') return json(held)
    if (refuse) return json({ error: 'schedule: window 1 has no days' }, 400)
    held = { ...held, ...(c.body as Pick<HeavySettings, 'schedule'>) }
    return json(held)
  })
  render(<HeavyWindowSection />)
  return calls
}

const puts = (calls: Call[]) => calls.filter((c) => c.method === 'PUT').map((c) => c.body)
const LABEL = 'Тяжёлые задачи старой медиатеки'
/** The choice's pop-up, which says the short word of the choice made. */
const choice = (now: string) => screen.findByRole('button', { name: `${LABEL}: ${now}` })
/** Opens the pop-up (now showing `now`) and picks the option whose name starts with `option`. */
async function pick(now: string, option: string) {
  await userEvent.click(await choice(now))
  await userEvent.click(await screen.findByRole('menuitemradio', { name: new RegExp(`^${option}`) }))
}

describe('«Тяжёлые задачи»: the window', () => {
  it('is off at first: «Когда никто не смотрит», and what runs at any time anyway', async () => {
    mount()
    expect(await choice('Когда не смотрят')).toBeInTheDocument()
    expect(screen.getByText('Новые файлы и ваши запросы обрабатываются в любое время, пока никто не смотрит.')).toBeInTheDocument()
    expect(screen.queryByRole('group', { name: /^Окно/ })).toBeNull()
    expect(screen.queryByText(/Время сервера/)).toBeNull()
  })

  it('«Только в заданные часы» saves the night window and shows the server zone', async () => {
    const calls = mount()
    await pick('Когда не смотрят', 'По часам')
    await waitFor(() => expect(puts(calls)).toEqual([{ schedule: { mode: 'windows', windows: [NIGHT] } }]))
    expect(screen.getByText('Время сервера (Europe/Dublin, UTC+0)')).toBeInTheDocument()
    const first = screen.getByRole('group', { name: 'Окно 1' })
    expect(within(first).getByLabelText('От')).toHaveValue('01:00')
    expect(within(first).getByLabelText('До')).toHaveValue('07:00')
    fireEvent.change(within(first).getByLabelText('До'), { target: { value: '08:30' } })
    await waitFor(() => expect(puts(calls).at(-1)).toEqual({ schedule: { mode: 'windows', windows: [{ ...NIGHT, to: '08:30' }] } }))
  })

  it('a new window is saved once it has a day, and holds back no other change', async () => {
    const calls = mount(settings({ schedule: { mode: 'windows', windows: [NIGHT] } }))
    await userEvent.click(await screen.findByRole('button', { name: 'Добавить окно' }))
    fireEvent.change(within(screen.getByRole('group', { name: 'Окно 1' })).getByLabelText('До'), { target: { value: '08:00' } })
    const longer = { ...NIGHT, to: '08:00' }
    await waitFor(() => expect(puts(calls).at(-1)).toEqual({ schedule: { mode: 'windows', windows: [longer] } }))
    // every save is one the server takes
    for (const put of puts(calls)) expect((put as Pick<HeavySettings, 'schedule'>).schedule.windows.every((w) => w.days.length > 0)).toBe(true)
    const second = screen.getByRole('group', { name: 'Окно 2' })
    await userEvent.click(within(second).getByRole('button', { name: 'сб' }))
    await waitFor(() => expect(puts(calls).at(-1)).toEqual({ schedule: { mode: 'windows', windows: [longer, { ...NIGHT, days: [6] }] } }))
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('names the offset alone when the server knows no zone name', async () => {
    mount(settings({ schedule: { mode: 'windows', windows: [NIGHT] }, timeZone: '', utcOffset: 'UTC+3' }))
    expect(await screen.findByText('Время сервера (UTC+3)')).toBeInTheDocument()
    expect(await choice('По часам')).toBeInTheDocument()
  })

  it('a failed save says so and reads the setting again', async () => {
    const calls = mount(settings(), true)
    await pick('Когда не смотрят', 'По часам')
    // what the server holds is what the row shows
    expect(await choice('Когда не смотрят')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('schedule: window 1 has no days')
    expect(calls.filter((c) => c.method === 'GET')).toHaveLength(2)
  })

  it('a save that never reaches the server says it could not', async () => {
    let gets = 0
    vi.stubGlobal(
      'fetch',
      vi.fn(async (_: RequestInfo | URL, init?: RequestInit) => {
        if (init?.method === 'PUT') return new Response('', { status: 502 })
        gets++
        return json(settings())
      }),
    )
    render(<HeavyWindowSection />)
    await pick('Когда не смотрят', 'По часам')
    await waitFor(() => expect(gets).toBe(2))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
  })

  it('a failed load says so', async () => {
    stubFetch(() => json({}))
    render(<HeavyWindowSection />)
    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось загрузить настройку')
    expect(screen.queryByRole('button', { name: new RegExp(`^${LABEL}`) })).toBeNull()
  })
})

describe('«Тяжёлые задачи»: the screen', () => {
  it('is a row of «Система» right after «Состояние»', () => {
    const health = MANAGE_SECTIONS.findIndex((s) => s.to === 'health')
    expect(MANAGE_SECTIONS[health + 1]).toEqual({ to: 'settings/heavy', label: 'settings.group.heavy', glyph: 'sliders', tint: 'indigo', group: 'server' })
  })

  it('is one of «Настройки сервера»', async () => {
    const values: Values = { quality: 1080, voice: 'dub', remoteQuality: '1080', remoteMusic: 'high', autoSubtitles: true, subtitleLangs: ['ru', 'en'], subtitlesAvailable: false }
    stubFetch((c) => (c.path === '/api/settings' ? json(values) : c.path === '/api/settings/heavy' ? json(settings()) : undefined))
    renderSettings('heavy')
    expect(await screen.findByRole('heading', { name: 'Тяжёлые задачи', level: 2 })).toBeInTheDocument()
    expect(await choice('Когда не смотрят')).toBeInTheDocument()
  })
})
