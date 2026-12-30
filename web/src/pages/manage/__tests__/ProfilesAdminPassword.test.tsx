// «Профили → Изменить»: an administrator's password is 10 characters or more,
// and a profile that becomes one sets a new password (its old one may be as
// short as a non-admin's). The form also says what a change of the password
// does to the profile's API keys and IPTV links.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { User } from '../../../api/types'
import { Profiles } from '../Profiles'

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const user = (over: Partial<User> = {}) => ({ id: 3, name: 'Мама', avatar: 'grad-2', hasPassword: true, isAdmin: false, isKid: false, maxRating: null, ...over }) as User

function show(profile: User) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/users') && (init?.method ?? 'GET') === 'GET') return json([profile])
      if (url.endsWith('/api/screen-time/limited')) return json({ userIds: [], passwordless: [] })
      return json({ error: 'нет' }, 404)
    }),
  )
  render(
    <MemoryRouter>
      <Profiles />
    </MemoryRouter>,
  )
}

afterEach(() => vi.unstubAllGlobals())

async function openForm() {
  await userEvent.click((await screen.findAllByRole('button', { name: /Изменить/ }))[0]!)
  return screen.findByRole('dialog', { name: 'Изменить профиль' })
}

describe('Profiles: an administrator’s password', () => {
  it('promoting a profile asks for a new password of 10 characters', async () => {
    show(user())
    await openForm()
    const save = screen.getByRole('button', { name: 'Сохранить' })
    expect(save).toBeEnabled()
    await userEvent.click(screen.getByRole('switch', { name: 'Администратор' }))
    expect(save).toBeDisabled() // its old password is not enough
    await userEvent.type(screen.getByLabelText('Новый пароль'), '123456789')
    expect(await screen.findByText('Не короче 10 символов')).toBeInTheDocument()
    expect(save).toBeDisabled()
    await userEvent.type(screen.getByLabelText('Новый пароль'), '0')
    expect(save).toBeEnabled()
  })

  it('an administrator keeps the password it has when it is saved', async () => {
    show(user({ isAdmin: true }))
    await openForm()
    expect(screen.getByRole('button', { name: 'Сохранить' })).toBeEnabled()
  })
})

describe('Profiles: a change of the password ends the API keys and IPTV links', () => {
  const KEYS = 'С новым паролем прежние ключи API этого профиля перестанут работать.'
  const LINKS = 'С новым паролем IPTV-ссылки этого профиля перестанут работать.'
  const BOTH = 'С новым паролем ключи API и IPTV-ссылки этого профиля перестанут работать.'
  const HOME = 'Без пароля профиль открывается только из домашней сети.'
  const DROP_KEYS = 'Без пароля профиль открывается только из домашней сети, а его ключи API перестанут работать.'
  const DROP_LINKS = 'Без пароля профиль открывается только из домашней сети, а его IPTV-ссылки перестанут работать.'
  const DROP_BOTH = 'Без пароля профиль открывается только из домашней сети, а его ключи API и IPTV-ссылки перестанут работать.'
  // of the profile's own password; the row of the app password has its own words
  const speaks = () => screen.queryByText(/^(С новым паролем|Без пароля).*перестанут работать/)

  it.each([
    ['keys', { apiKeys: true }, KEYS, DROP_KEYS],
    ['links', { iptvLinks: true }, LINKS, DROP_LINKS],
    ['keys and links', { apiKeys: true, iptvLinks: true }, BOTH, DROP_BOTH],
  ])('names the %s the profile has, before the save', async (_, has, typed, dropped) => {
    show(user(has))
    await openForm()
    expect(speaks()).toBeNull()
    await userEvent.type(screen.getByLabelText('Новый пароль'), '12345')
    expect(screen.getByText(typed)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Убрать пароль' }))
    expect(screen.getByText(dropped)).toBeInTheDocument()
  })

  it('says so for the first password of a profile too', async () => {
    show(user({ hasPassword: false, iptvLinks: true }))
    await openForm()
    expect(speaks()).toBeNull()
    await userEvent.type(screen.getByLabelText('Пароль'), '12345')
    expect(screen.getByText(LINKS)).toBeInTheDocument()
  })

  it('says nothing of keys or links a profile does not have', async () => {
    show(user())
    await openForm()
    await userEvent.type(screen.getByLabelText('Новый пароль'), '12345')
    expect(speaks()).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Убрать пароль' }))
    expect(screen.getByText(HOME)).toBeInTheDocument()
    expect(speaks()).toBeNull()
  })

  it('names only the links for a kid, who has no keys', async () => {
    show(user({ isKid: true, apiKeys: true, iptvLinks: true }))
    await openForm()
    await userEvent.type(screen.getByLabelText('Новый пароль'), '12345')
    expect(screen.getByText(LINKS)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Убрать пароль' }))
    expect(screen.getByText(DROP_LINKS)).toBeInTheDocument()
  })

  it('says that a reset app password ends the links', async () => {
    show(user())
    await openForm()
    expect(screen.getByText(/читалки выйдут.*IPTV-ссылки профиля перестанут работать/)).toBeInTheDocument()
  })
})
