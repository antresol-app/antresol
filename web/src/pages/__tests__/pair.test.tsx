// «Вход на телевизоре» (/pair?code=…): the device shown from the code in the
// address, approve and deny, an admin's choice of profile, the remote
// warning, a code typed by hand and a dead code; «Войти на ТВ как» (the
// server's choices: oneself or a Family, a Family that is not open and why),
// a request bound to a profile, and the one-time «create a Family» hint.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router'
import type { User } from '../../api/types'
import { session } from '../../state/session'
import { Pair } from '../Pair'

const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
const adult: User = { id: 2, name: 'Мама', avatar: 'grad-3', hasPassword: true, isAdmin: false, isKid: false, maxRating: null }
const admin: User = { ...adult, id: 1, name: 'Папа', isAdmin: true }
const req = (remote = false) => ({
  code: 'ABC234',
  device: { name: 'Гостиная', model: 'Android TV', version: '3.1' },
  remote,
  createdAt: '2026-11-14T12:00:00Z',
  expiresAt: '2026-11-14T12:05:00Z',
})

type Call = [string, string | undefined, unknown]
function serve(user: User, extra?: (url: string, body: unknown) => Response | undefined) {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push([url, init?.method, body])
      const r = extra?.(url, body)
      if (r) return r
      if (url.endsWith('/api/login')) return json(user)
      if (url.endsWith('/api/profiles'))
        return json([
          { id: 1, name: 'Папа', avatar: 'grad-1', hasPassword: true },
          { id: 3, name: 'Вася', avatar: 'grad-2', hasPassword: true },
        ])
      if (url.endsWith('/api/auth/pair/lookup')) return json(req())
      if (url.endsWith('/api/auth/pair/approve')) return json({ ok: true, userId: body.userId || user.id })
      if (url.endsWith('/api/auth/pair/deny')) return new Response(null, { status: 204 })
      return json({})
    }),
  )
  return calls
}

async function open(user: User, path: string, extra?: (url: string, body: unknown) => Response | undefined) {
  const calls = serve(user, extra)
  await session.login(user.id)
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/pair" element={<Pair />} />
      </Routes>
    </MemoryRouter>,
  )
  return calls
}

const pairCalls = (calls: Call[]) => calls.filter(([u]) => u.includes('/api/auth/pair/'))

beforeEach(() => session.reset())
afterEach(() => vi.unstubAllGlobals())

describe('Pair', () => {
  it('shows the device from the code and approves it for the caller', async () => {
    const calls = await open(adult, '/pair?code=abc-234&sid=srv')
    expect(await screen.findByText('Гостиная')).toBeInTheDocument()
    expect(screen.getByText('Android TV')).toBeInTheDocument()
    expect(screen.getByText('Мама')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Вход подтверждён')).toBeInTheDocument()
    expect(screen.getByText('Телевизор открывает профиль «Мама».')).toBeInTheDocument()
    expect(pairCalls(calls)).toEqual([
      ['/api/auth/pair/lookup', 'POST', { code: 'ABC234' }],
      ['/api/auth/pair/approve', 'POST', { code: 'ABC234', userId: 0 }],
    ])
  })

  it('denies', async () => {
    const calls = await open(adult, '/pair?code=ABC234')
    await userEvent.click(await screen.findByRole('button', { name: 'Отклонить' }))
    expect(await screen.findByText('Вход отклонён')).toBeInTheDocument()
    expect(pairCalls(calls).at(-1)).toEqual(['/api/auth/pair/deny', 'POST', { code: 'ABC234' }])
  })

  it('lets an admin sign the TV in to another profile', async () => {
    const calls = await open(admin, '/pair?code=ABC234')
    await screen.findByText('Гостиная')
    await userEvent.click(await screen.findByRole('button', { name: /Профиль/ }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Вася' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Телевизор открывает профиль «Вася».')).toBeInTheDocument()
    expect(pairCalls(calls).at(-1)).toEqual(['/api/auth/pair/approve', 'POST', { code: 'ABC234', userId: 3 }])
  })

  it('warns about a device outside the home network', async () => {
    await open(adult, '/pair?code=ABC234', (url) => (url.endsWith('/lookup') ? json(req(true)) : undefined))
    expect(await screen.findByText('Устройство не в домашней сети')).toBeInTheDocument()
  })

  it('takes a typed code, and says when a code is dead', async () => {
    const calls = await open(adult, '/pair', (url, body) =>
      url.endsWith('/lookup') && (body as { code: string }).code === 'ZZZ999' ? json({ error: 'Код не найден или устарел' }, 404) : undefined,
    )
    const field = screen.getByLabelText('Код с экрана телевизора')
    const go = screen.getByRole('button', { name: 'Продолжить' })
    expect(go).toBeDisabled()
    await userEvent.type(field, 'zzz-999')
    await userEvent.click(go)
    expect(await screen.findByText('Код не найден или устарел')).toBeInTheDocument()
    await userEvent.clear(screen.getByLabelText('Код с экрана телевизора'))
    await userEvent.type(screen.getByLabelText('Код с экрана телевизора'), 'abc234')
    await userEvent.click(screen.getByRole('button', { name: 'Продолжить' }))
    expect(await screen.findByText('Гостиная')).toBeInTheDocument()
    await waitFor(() => expect(pairCalls(calls).map((c) => c[2])).toEqual([{ code: 'ZZZ999' }, { code: 'ABC234' }]))
  })
})

// «Войти на ТВ как»: what the server's lookup offers (choices, selected, target, hint).
const daria: User = { id: 2, name: 'Daria', avatar: 'grad-3', hasPassword: true, isAdmin: false, isKid: false, maxRating: null }
const self = { id: 2, name: 'Daria', avatar: 'grad-3', kind: 'self', isKid: false, disabled: false, reason: '', note: '' }
const family = { id: 7, name: 'Семья', avatar: 'grad-5', kind: 'family', isKid: false, members: ['Daria', 'Павел'], disabled: false, reason: '', note: '' }
const pwNote = 'У «Семья» есть пароль. Задайте пароль своему профилю, чтобы открывать «Семью» с телефона'
const target = { id: 7, name: 'Daria', avatar: 'grad-3', isFamily: false, isKid: false, hasPassword: true }
const offer = (more: Record<string, unknown>) => (url: string) => (url.endsWith('/lookup') ? json({ ...req(), hint: '', ...more }) : undefined)
const hintCalls = (calls: Call[]) => calls.filter(([u]) => u.endsWith('/api/auth/pair/hint-seen'))
const profileReads = (calls: Call[]) => calls.filter(([u]) => u.endsWith('/api/profiles'))

describe('Pair: «Войти на ТВ как»', () => {
  it('offers oneself and a Family, the Family preselected, and approves the picked one', async () => {
    const calls = await open(daria, '/pair?code=ABC234', offer({ choices: [self, family], selected: 7 }))
    expect(await screen.findByRole('heading', { name: 'Войти на ТВ как' })).toBeInTheDocument()
    const mine = screen.getByRole('button', { name: /Лично/ })
    const shared = screen.getByRole('button', { name: /Семья/ })
    expect(within(mine).getByText('Daria')).toBeInTheDocument()
    expect(within(shared).getByText('Daria, Павел')).toBeInTheDocument()
    expect(shared).toHaveAttribute('aria-pressed', 'true')
    expect(mine).toHaveAttribute('aria-pressed', 'false')
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Телевизор открывает профиль «Семья».')).toBeInTheDocument()
    expect(pairCalls(calls).at(-1)).toEqual(['/api/auth/pair/approve', 'POST', { code: 'ABC234', userId: 7 }])
  })

  it('«Лично» approves with userId 0', async () => {
    const calls = await open(daria, '/pair?code=ABC234', offer({ choices: [self, family], selected: 7 }))
    await userEvent.click(await screen.findByRole('button', { name: /Лично/ }))
    expect(screen.getByRole('button', { name: /Лично/ })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: /Семья/ })).toHaveAttribute('aria-pressed', 'false')
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Телевизор открывает профиль «Daria».')).toBeInTheDocument()
    expect(pairCalls(calls).at(-1)).toEqual(['/api/auth/pair/approve', 'POST', { code: 'ABC234', userId: 0 }])
  })

  it("an admin's list has the other profiles, and picks one by its id", async () => {
    const boss = { ...self, id: 1, name: 'Папа' }
    const vasya = { id: 3, name: 'Вася', avatar: 'grad-2', kind: 'profile', isKid: true, disabled: false, reason: '', note: '' }
    const calls = await open(admin, '/pair?code=ABC234', offer({ choices: [boss, vasya], selected: 1 }))
    await userEvent.click(await screen.findByRole('button', { name: /Вася/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Телевизор открывает профиль «Вася».')).toBeInTheDocument()
    expect(pairCalls(calls).at(-1)).toEqual(['/api/auth/pair/approve', 'POST', { code: 'ABC234', userId: 3 }])
    // the server's list is all there is: the profiles are not read for a pop-up
    expect(profileReads(calls)).toEqual([])
  })

  it('shows why a Family cannot be picked, and it cannot be', async () => {
    const shut = { ...family, disabled: true, reason: 'family-password', note: pwNote }
    const calls = await open(daria, '/pair?code=ABC234', offer({ choices: [self, shut], selected: 2 }))
    const row = await screen.findByRole('button', { name: /Семья/ })
    expect(row).toBeDisabled()
    expect(within(row).getByText(pwNote)).toBeInTheDocument()
    expect(within(row).queryByText('Daria, Павел')).not.toBeInTheDocument()
    await userEvent.click(row)
    expect(screen.getByRole('button', { name: /Лично/ })).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Телевизор открывает профиль «Daria».')).toBeInTheDocument()
    expect(pairCalls(calls).at(-1)).toEqual(['/api/auth/pair/approve', 'POST', { code: 'ABC234', userId: 0 }])
  })

  it('cannot approve while the picked choice is not open', async () => {
    const shut = { ...self, disabled: true, reason: 'remote-passwordless', note: 'Задайте пароль, чтобы входить вне дома' }
    await open(daria, '/pair?code=ABC234', offer({ choices: [shut], selected: 2 }))
    expect(await screen.findByText('Задайте пароль, чтобы входить вне дома')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Подтвердить вход' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Отклонить' })).toBeEnabled()
  })

  it('an answer without choices keeps the old view', async () => {
    const calls = await open(admin, '/pair?code=ABC234')
    expect(await screen.findByRole('button', { name: /Профиль/ })).toBeInTheDocument()
    expect(profileReads(calls)).toHaveLength(1)
    expect(screen.queryByRole('heading', { name: 'Войти на ТВ как' })).not.toBeInTheDocument()
    expect(screen.queryByText(/Смотрите вместе/)).not.toBeInTheDocument()
  })
})

describe('Pair: a request bound to a profile', () => {
  it('names the profile, offers no choice and approves with userId 0', async () => {
    const calls = await open(daria, '/pair?code=ABC234', offer({ target, choices: [{ ...self, id: 7 }], selected: 7 }))
    expect(await screen.findByText('Телевизор просит вход в «Daria»')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Войти на ТВ как' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Лично/ })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Телевизор открывает профиль «Daria».')).toBeInTheDocument()
    expect(pairCalls(calls).at(-1)).toEqual(['/api/auth/pair/approve', 'POST', { code: 'ABC234', userId: 0 }])
  })

  it("says why it cannot be opened: approve is off, decline is on", async () => {
    const shut = { ...family, disabled: true, reason: 'not-allowed', note: 'Подтвердить вход в «Семья» может участник «Семьи» или администратор' }
    const calls = await open(daria, '/pair?code=ABC234', offer({ target: { ...target, name: 'Семья', isFamily: true }, choices: [shut], selected: 7 }))
    expect(await screen.findByText('Телевизор просит вход в «Семья»')).toBeInTheDocument()
    const note = screen.getByRole('alert')
    expect(note).toHaveTextContent('Подтвердить вход в «Семья» может участник «Семьи» или администратор')
    expect(screen.getByRole('button', { name: 'Подтвердить вход' })).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'Отклонить' }))
    expect(await screen.findByText('Вход отклонён')).toBeInTheDocument()
    expect(pairCalls(calls).at(-1)).toEqual(['/api/auth/pair/deny', 'POST', { code: 'ABC234' }])
  })

  it('has no hint and reports none, even if the server sent one; an admin reads no list of profiles for it', async () => {
    const calls = await open(admin, '/pair?code=ABC234', offer({ target, choices: [{ ...self, id: 7 }], selected: 7, hint: 'create' }))
    expect(await screen.findByText('Телевизор просит вход в «Daria»')).toBeInTheDocument()
    expect(screen.queryByText(/Смотрите вместе/)).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Создать' })).not.toBeInTheDocument()
    expect(hintCalls(calls)).toEqual([])
    expect(profileReads(calls)).toEqual([])
  })
})

describe('Pair: the «create a Family» hint', () => {
  const text = 'Смотрите вместе? Создайте профиль «Семья» — общий прогресс для всех на этом ТВ.'

  it('offers an admin to create one, and reports it shown once', async () => {
    const lookup = offer({ choices: [{ ...self, id: 1, name: 'Папа' }], selected: 1, hint: 'create' })
    const calls = await open(admin, '/pair?code=ABC234', (url) => (url.endsWith('/approve') ? json({ error: 'Нет связи с сервером' }, 500) : lookup(url)))
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Создать' })).toHaveAttribute('href', '/manage/profiles?add=family')
    expect(screen.queryByText('Попросите администратора')).not.toBeInTheDocument()
    await waitFor(() => expect(hintCalls(calls)).toEqual([['/api/auth/pair/hint-seen', 'POST', undefined]]))
    // a failed approve shows the page again: the hint is not reported a second time
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Нет связи с сервером')).toBeInTheDocument()
    expect(screen.getByText(text)).toBeInTheDocument()
    expect(hintCalls(calls)).toHaveLength(1)
  })

  it('a failed report changes nothing on the page and is made again with the next request that has a hint', async () => {
    let tries = 0
    const lookup = offer({ choices: [{ ...self, id: 1, name: 'Папа' }], selected: 1, hint: 'create' })
    const calls = await open(admin, '/pair?code=ABC234', (url) => {
      if (url.endsWith('/hint-seen')) return ++tries === 1 ? json({ error: 'Нет связи с сервером' }, 500) : new Response(null, { status: 204 })
      return lookup(url)
    })
    expect(await screen.findByText(text)).toBeInTheDocument()
    await waitFor(() => expect(hintCalls(calls)).toHaveLength(1))
    // the page is as it was: the hint stays, and the TV can still be approved
    expect(screen.getByText(text)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить вход' }))
    expect(await screen.findByText('Вход подтверждён')).toBeInTheDocument()
    expect(hintCalls(calls)).toHaveLength(1)
    // the next code brings the hint again, and the report goes out again
    await userEvent.click(screen.getByRole('button', { name: 'Ввести другой код' }))
    await userEvent.type(screen.getByLabelText('Код с экрана телевизора'), 'abc234')
    await userEvent.click(screen.getByRole('button', { name: 'Продолжить' }))
    expect(await screen.findByText(text)).toBeInTheDocument()
    await waitFor(() => expect(hintCalls(calls)).toHaveLength(2))
  })

  it('tells others to ask an administrator, with no link', async () => {
    const calls = await open(daria, '/pair?code=ABC234', offer({ choices: [self], selected: 2, hint: 'ask-admin' }))
    expect(await screen.findByText(text)).toBeInTheDocument()
    expect(screen.getByText('Попросите администратора')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Создать' })).not.toBeInTheDocument()
    await waitFor(() => expect(hintCalls(calls)).toHaveLength(1))
  })

  it('shows nothing and reports nothing when the server has none', async () => {
    const calls = await open(admin, '/pair?code=ABC234', offer({ choices: [{ ...self, id: 1, name: 'Папа' }], selected: 1, hint: '' }))
    await screen.findByRole('heading', { name: 'Войти на ТВ как' })
    expect(screen.queryByText(text)).not.toBeInTheDocument()
    expect(hintCalls(calls)).toHaveLength(0)
  })
})
