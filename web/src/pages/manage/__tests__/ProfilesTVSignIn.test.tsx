// «Профили»: the «Вход на ТВ» row under the list, next to «Устройства всех
// профилей». Its sheet chooses what a TV does at a change of profile (the
// server's `tvRememberProfiles`); an older server, or a viewer who is not an
// administrator, has no such row.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { User } from '../../../api/types'
import { Profiles } from '../Profiles'

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const mama = { id: 1, name: 'Daria', avatar: 'grad-2', hasPassword: true, isAdmin: true, isKid: false, maxRating: null, isFamily: false } as User

type Server = {
  /** The server's setting; `'absent'`: an older server whose settings have none; `'denied'`: GET /api/settings is refused. */
  remember: boolean | 'absent' | 'denied'
  /** A PUT of the setting is refused with this text. */
  refuse?: string
  /** A PUT waits for this before the server answers (a save in flight). */
  hold?: Promise<void>
  /** A PUT is answered with this value, whatever it asked for. */
  answer?: boolean
}

/** Shows «Профили»; `puts` has the bodies of every PUT /api/settings, `settingsRead` settles once the setting was asked for. */
function show(server: Server) {
  const puts: unknown[] = []
  let read = () => {}
  const settingsRead = new Promise<void>((done) => (read = done))
  let remember = server.remember
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (url.endsWith('/api/users')) return json([mama])
      if (url.endsWith('/api/screen-time/limited')) return json({ userIds: [], passwordless: [] })
      if (url.endsWith('/api/settings') && method === 'GET') {
        read()
        if (remember === 'denied') return json({ error: 'Только для администратора' }, 403)
        return json(remember === 'absent' ? { kidRequests: true } : { tvRememberProfiles: remember })
      }
      if (url.endsWith('/api/settings') && method === 'PUT') {
        const body = JSON.parse(String(init?.body)) as { tvRememberProfiles: boolean }
        puts.push(body)
        await server.hold
        if (server.refuse) return json({ error: server.refuse }, 500)
        remember = server.answer ?? body.tvRememberProfiles
        return json({ tvRememberProfiles: remember })
      }
      return json({ error: 'нет' }, 404)
    }),
  )
  render(
    <MemoryRouter>
      <Profiles />
    </MemoryRouter>,
  )
  return { puts, settingsRead }
}

afterEach(() => vi.unstubAllGlobals())

const row = () => screen.findByRole('button', { name: /Вход на ТВ/ })

describe('Profiles: «Вход на ТВ»', () => {
  it('is the second row of the group with «Устройства всех профилей», with the current choice as its value', async () => {
    show({ remember: false })
    const tv = await row()
    const devices = screen.getByRole('button', { name: /Устройства всех профилей/ })
    const group = devices.closest('ul')!
    expect(tv.closest('ul')).toBe(group)
    expect(within(group).getAllByRole('button').map((b) => b.textContent)).toEqual([expect.stringContaining('Устройства всех профилей'), expect.stringContaining('Вход на ТВ')])
    expect(tv).toHaveTextContent('Спрашивать')
    expect(tv).not.toHaveTextContent('Помнить всех')
  })

  it('says «Помнить всех» when the server remembers the TV\'s profiles', async () => {
    show({ remember: true })
    expect(await row()).toHaveTextContent('Помнить всех')
  })

  it('opens a sheet with the two choices, their hints and the note about a kid profile; the current choice is marked', async () => {
    show({ remember: false })
    await userEvent.click(await row())
    const sheet = await screen.findByRole('dialog', { name: 'Вход на ТВ' })
    const ask = within(sheet).getByRole('button', { name: /Спрашивать при каждой смене профиля/ })
    const remember = within(sheet).getByRole('button', { name: /Помнить всех, кто входил на этом ТВ/ })
    expect(ask).toHaveTextContent('QR или пароль')
    expect(remember).toHaveTextContent('Переключение без пароля')
    expect(ask).toHaveAttribute('aria-pressed', 'true')
    expect(remember).toHaveAttribute('aria-pressed', 'false')
    expect(within(sheet).getByText('Из детского профиля во взрослый — всё равно с подтверждением')).toBeInTheDocument()
  })

  it('«Помнить всех» is saved alone and the row\'s value follows; choosing «Спрашивать» saves false', async () => {
    const { puts } = show({ remember: false })
    await userEvent.click(await row())
    const sheet = await screen.findByRole('dialog', { name: 'Вход на ТВ' })
    await userEvent.click(within(sheet).getByRole('button', { name: /Помнить всех, кто входил на этом ТВ/ }))
    await waitFor(() => expect(puts).toEqual([{ tvRememberProfiles: true }]))
    await waitFor(() => expect(screen.getByRole('button', { name: /Вход на ТВ/, hidden: true })).toHaveTextContent('Помнить всех'))
    expect(within(sheet).getByRole('button', { name: /Помнить всех, кто входил/ })).toHaveAttribute('aria-pressed', 'true')
    expect(within(sheet).getByRole('button', { name: /Спрашивать при каждой/ })).toHaveAttribute('aria-pressed', 'false')
    await userEvent.click(within(sheet).getByRole('button', { name: /Спрашивать при каждой/ }))
    await waitFor(() => expect(puts).toEqual([{ tvRememberProfiles: true }, { tvRememberProfiles: false }]))
    await waitFor(() => expect(screen.getByRole('button', { name: /Вход на ТВ/, hidden: true })).toHaveTextContent('Спрашивать'))
  })

  it('a refusal of the server is said in the sheet and the choice goes back', async () => {
    const { puts } = show({ remember: false, refuse: 'Не удалось сохранить' })
    await userEvent.click(await row())
    const sheet = await screen.findByRole('dialog', { name: 'Вход на ТВ' })
    await userEvent.click(within(sheet).getByRole('button', { name: /Помнить всех, кто входил на этом ТВ/ }))
    expect(await within(sheet).findByRole('alert')).toHaveTextContent('Не удалось сохранить')
    expect(puts).toEqual([{ tvRememberProfiles: true }])
    expect(within(sheet).getByRole('button', { name: /Спрашивать при каждой/ })).toHaveAttribute('aria-pressed', 'true')
    expect(within(sheet).getByRole('button', { name: /Помнить всех, кто входил/ })).toHaveAttribute('aria-pressed', 'false')
    // the row under the sheet still says what the server keeps
    expect(screen.getByRole('button', { name: /Вход на ТВ/, hidden: true })).toHaveTextContent('Спрашивать')
  })

  it('a second tap while a save is in flight is ignored', async () => {
    let release = () => {}
    const hold = new Promise<void>((done) => (release = done))
    const { puts } = show({ remember: false, hold })
    await userEvent.click(await row())
    const sheet = await screen.findByRole('dialog', { name: 'Вход на ТВ' })
    await userEvent.click(within(sheet).getByRole('button', { name: /Помнить всех, кто входил на этом ТВ/ }))
    await waitFor(() => expect(puts).toEqual([{ tvRememberProfiles: true }]))
    await userEvent.click(within(sheet).getByRole('button', { name: /Спрашивать при каждой/ }))
    await act(async () => {})
    expect(puts).toEqual([{ tvRememberProfiles: true }])
    expect(within(sheet).getByRole('button', { name: /Помнить всех, кто входил/ })).toHaveAttribute('aria-pressed', 'true')
    release()
    await waitFor(() => expect(screen.getByRole('button', { name: /Вход на ТВ/, hidden: true })).toHaveTextContent('Помнить всех'))
    expect(puts).toEqual([{ tvRememberProfiles: true }])
  })

  it('the row and the sheet show the value the server answered, not the one asked for', async () => {
    const { puts } = show({ remember: false, answer: false })
    await userEvent.click(await row())
    const sheet = await screen.findByRole('dialog', { name: 'Вход на ТВ' })
    await userEvent.click(within(sheet).getByRole('button', { name: /Помнить всех, кто входил на этом ТВ/ }))
    await waitFor(() => expect(puts).toEqual([{ tvRememberProfiles: true }]))
    await waitFor(() => expect(within(sheet).getByRole('button', { name: /Спрашивать при каждой/ })).toHaveAttribute('aria-pressed', 'true'))
    expect(within(sheet).getByRole('button', { name: /Помнить всех, кто входил/ })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.getByRole('button', { name: /Вход на ТВ/, hidden: true })).toHaveTextContent('Спрашивать')
  })

  it('no row when the settings are refused (not an administrator)', async () => {
    const { settingsRead } = show({ remember: 'denied' })
    await screen.findByRole('button', { name: /Устройства всех профилей/ })
    await settingsRead
    await act(async () => {})
    expect(screen.queryByRole('button', { name: /Вход на ТВ/ })).toBeNull()
  })

  it('no row when the server does not know the setting (an older core)', async () => {
    const { settingsRead } = show({ remember: 'absent' })
    await screen.findByRole('button', { name: /Устройства всех профилей/ })
    await settingsRead
    await act(async () => {})
    expect(screen.queryByRole('button', { name: /Вход на ТВ/ })).toBeNull()
  })
})
