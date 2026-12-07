// «Профили»: a «Семья» profile (the household's shared one), the «В Семье»
// switch on a person's profile and the members' switches in the Family's sheet.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation } from 'react-router'
import type { User } from '../../../api/types'
import { Profiles } from '../Profiles'

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const person = (id: number, name: string, over: Partial<User> = {}) =>
  ({ id, name, avatar: 'grad-2', hasPassword: true, isAdmin: false, isKid: false, maxRating: null, isFamily: false, ...over }) as User
const family = (id: number, name: string, over: Partial<User> = {}) => person(id, name, { isFamily: true, hasPassword: false, ...over })

type Call = { method: string; url: string; body: unknown }
type Calls = Call[] & { reads: string[] }

/** The address the router is at, for the tests that look at it. */
function Where() {
  return <p data-testid="where">{useLocation().search}</p>
}

/**
 * Shows «Профили» over `users`; every request that is not a read is kept in the returned list
 * (its `reads`: the addresses read). `fail(call)`: that request is lost (the network);
 * `hold(call)`: its answer (or loss) waits for the promise it gives.
 */
function show(
  users: User[],
  { entry = '/manage/profiles', fail, hold }: { entry?: string; fail?: (c: Call) => boolean; hold?: (c: Call) => Promise<void> | undefined } = {},
) {
  const calls = Object.assign([] as Call[], { reads: [] as string[] }) as Calls
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (method === 'GET') {
        calls.reads.push(url)
        if (url.endsWith('/api/users')) return json(users)
        if (url.endsWith('/api/screen-time/limited')) return json({ userIds: [], passwordless: [] })
        if (url.endsWith('/api/service-profiles')) return json([])
        return json({ error: 'нет' }, 404)
      }
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body
      const call = { method, url, body }
      calls.push(call)
      await hold?.(call)
      if (fail?.(call)) throw new TypeError('network')
      if (url.endsWith('/api/users') && method === 'POST') return json({ id: 50, ...(body as object) }, 201)
      if (method === 'PATCH') return json({ id: Number(url.split('/').pop()), ...(body as object) })
      return new Response(null, { status: 204 })
    }),
  )
  render(
    <MemoryRouter initialEntries={[entry]}>
      <Profiles />
      <Where />
    </MemoryRouter>,
  )
  return calls
}

afterEach(() => vi.unstubAllGlobals())

/** Opens «Изменить» on the profile named `name`. */
async function openEdit(name: string) {
  const li = (await screen.findByText(name)).closest('li')!
  await userEvent.click(within(li).getByRole('button', { name: /Изменить/ }))
  return screen.findByRole('dialog', { name: 'Изменить профиль' })
}

describe('Profiles: «Семья»', () => {
  it('«Добавить» offers a «Семья» profile; its sheet has the name «Семья», no «Администратор» or «Детский профиль», and saves family: true', async () => {
    const calls = show([person(1, 'Мама')])
    await screen.findByText('Мама')
    await userEvent.click(screen.getByRole('button', { name: 'Добавить' }))
    await userEvent.click(screen.getByRole('menuitem', { name: 'Профиль «Семья»' }))
    const sheet = await screen.findByRole('dialog', { name: 'Профиль «Семья»' })
    expect(within(sheet).getByLabelText('Имя')).toHaveValue('Семья')
    expect(within(sheet).queryByRole('switch', { name: 'Администратор' })).toBeNull()
    expect(within(sheet).queryByRole('switch', { name: 'Детский профиль' })).toBeNull()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]).toMatchObject({ method: 'POST', url: '/api/users', body: { name: 'Семья', family: true, isAdmin: false, isKid: false } })
  })

  it('the other item of «Добавить» is the ordinary new profile, with no family flag', async () => {
    const calls = show([person(1, 'Мама')])
    await screen.findByText('Мама')
    await userEvent.click(screen.getByRole('button', { name: 'Добавить' }))
    await userEvent.click(screen.getByRole('menuitem', { name: 'Новый профиль' }))
    const sheet = await screen.findByRole('dialog', { name: 'Новый профиль' })
    expect(within(sheet).getByLabelText('Имя')).toHaveValue('')
    expect(within(sheet).getByRole('switch', { name: 'Детский профиль' })).toBeInTheDocument()
    await userEvent.type(within(sheet).getByLabelText('Имя'), 'Гость')
    await userEvent.click(within(sheet).getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]!.body).not.toHaveProperty('family')
  })

  it('a Family\'s sheet takes an age limit and a password, and saves them with family left out', async () => {
    const calls = show([family(7, 'Семья')])
    const sheet = await openEdit('Семья')
    expect(within(sheet).queryByRole('switch', { name: 'Администратор' })).toBeNull()
    expect(within(sheet).queryByRole('switch', { name: 'Детский профиль' })).toBeNull()
    await userEvent.click(within(sheet).getByRole('button', { name: /Возрастное ограничение/ }))
    await userEvent.click(screen.getByRole('menuitemradio', { name: '12+' }))
    await userEvent.click(within(sheet).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]).toMatchObject({ method: 'PATCH', url: '/api/users/7', body: { maxRating: '12+', isKid: false, isAdmin: false } })
    expect(calls[0]!.body).not.toHaveProperty('family')
  })

  it('a person\'s sheet has the «В Семье» switch; it adds and removes the member at once', async () => {
    const calls = show([person(1, 'Мама'), person(2, 'Папа', { families: [7] }), family(7, 'Семья')])
    const sheet = await openEdit('Мама')
    const sw = within(sheet).getByRole('switch', { name: 'В Семье' })
    expect(sw).toHaveAttribute('aria-checked', 'false')
    await userEvent.click(sw)
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]).toMatchObject({ method: 'PUT', url: '/api/users/7/members/1' })
    await waitFor(() => expect(within(sheet).getByRole('switch', { name: 'В Семье' })).toHaveAttribute('aria-checked', 'true'))
    await userEvent.click(within(sheet).getByRole('switch', { name: 'В Семье' }))
    await waitFor(() => expect(calls).toHaveLength(2))
    expect(calls[1]).toMatchObject({ method: 'DELETE', url: '/api/users/7/members/1' })
    expect(within(sheet).getByRole('switch', { name: 'В Семье' })).toHaveAttribute('aria-checked', 'false')
  })

  it('a member starts switched on', async () => {
    show([person(2, 'Папа', { families: [7] }), family(7, 'Семья')])
    const sheet = await openEdit('Папа')
    expect(within(sheet).getByRole('switch', { name: 'В Семье' })).toHaveAttribute('aria-checked', 'true')
  })

  it('with several Families each has its own switch named after it, and they are independent', async () => {
    const calls = show([person(1, 'Мама', { families: [8] }), family(7, 'Семья'), family(8, 'Дача')])
    const sheet = await openEdit('Мама')
    expect(within(sheet).queryByRole('switch', { name: 'В Семье' })).toBeNull()
    expect(within(sheet).getByRole('switch', { name: 'В «Семья»' })).toHaveAttribute('aria-checked', 'false')
    expect(within(sheet).getByRole('switch', { name: 'В «Дача»' })).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(within(sheet).getByRole('switch', { name: 'В «Семья»' }))
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]).toMatchObject({ method: 'PUT', url: '/api/users/7/members/1' })
    expect(within(sheet).getByRole('switch', { name: 'В «Дача»' })).toHaveAttribute('aria-checked', 'true')
  })

  it('a failed change leaves the switch as it was and says so', async () => {
    show([person(1, 'Мама'), family(7, 'Семья')])
    const sheet = await openEdit('Мама')
    vi.stubGlobal('fetch', vi.fn(async () => json({ error: 'Нельзя' }, 400)))
    await userEvent.click(within(sheet).getByRole('switch', { name: 'В Семье' }))
    expect(await within(sheet).findByRole('alert')).toHaveTextContent('Нельзя')
    expect(within(sheet).getByRole('switch', { name: 'В Семье' })).toHaveAttribute('aria-checked', 'false')
  })

  it('no switch without a Family, on a Family, on a managed account or on a new profile', async () => {
    show([person(1, 'Мама')])
    expect(within(await openEdit('Мама')).queryByRole('switch', { name: /В Семье|В «/ })).toBeNull()
    vi.unstubAllGlobals()
    cleanup()
    show([family(7, 'Семья'), family(8, 'Дача'), person(9, 'Гостиная', { ownerId: 1 }), person(1, 'Мама')])
    expect(within(await openEdit('Семья')).queryByRole('switch', { name: /В Семье|В «/ })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Отмена' }))
    expect(within(await openEdit('Гостиная')).queryByRole('switch', { name: /В Семье|В «/ })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Отмена' }))
    await userEvent.click(screen.getByRole('button', { name: 'Добавить' }))
    await userEvent.click(screen.getByRole('menuitem', { name: 'Новый профиль' }))
    expect(within(await screen.findByRole('dialog', { name: 'Новый профиль' })).queryByRole('switch', { name: /В Семье|В «/ })).toBeNull()
  })

  it('the row of a Family says how many members it has', async () => {
    show([person(1, 'Мама', { families: [7] }), person(2, 'Папа', { families: [7] }), person(3, 'Бабушка'), family(7, 'Семья'), family(8, 'Дача'), person(4, 'Сын', { families: [8] })])
    const li = (await screen.findByText('Семья')).closest('li')!
    expect(within(li).getByText('Семья · 2 участника')).toBeInTheDocument()
    expect(within(screen.getByText('Дача').closest('li')!).getByText('Семья · 1 участник')).toBeInTheDocument()
  })

  it('the owner\'s example: four profiles and a Family, of which only the second and fourth are in it', async () => {
    show([
      person(1, 'Мама'),
      person(2, 'Папа', { families: [7] }),
      person(3, 'Бабушка'),
      person(4, 'Сын', { families: [7], isKid: true, maxRating: '12+' }),
      family(7, 'Семья', { maxRating: '12+' }),
    ])
    const sheet = await openEdit('Семья')
    const members = within(sheet).getByRole('region', { name: 'Участники' })
    // every person is a row; the switches say who is in
    expect(within(members).getAllByRole('listitem')).toHaveLength(4)
    for (const [name, on] of [['Мама', false], ['Папа', true], ['Бабушка', false], ['Сын', true]] as const) {
      expect(within(members).getByRole('switch', { name })).toHaveAttribute('aria-checked', String(on))
    }
    for (const [name, on] of [['Мама', false], ['Папа', true], ['Бабушка', false], ['Сын', true]] as const) {
      await userEvent.click(screen.getByRole('button', { name: 'Отмена' }))
      const edit = await openEdit(name)
      expect(within(edit).getByRole('switch', { name: 'В Семье' })).toHaveAttribute('aria-checked', String(on))
    }
  })

  it('a Family without members: every person is there with the switch off, and no notice', async () => {
    show([person(1, 'Мама'), family(7, 'Семья')])
    const sheet = await openEdit('Семья')
    const members = within(sheet).getByRole('region', { name: 'Участники' })
    expect(within(members).getByRole('switch', { name: 'Мама' })).toHaveAttribute('aria-checked', 'false')
    expect(within(sheet).queryByText(/Ребёнок сможет выбрать/)).toBeNull()
  })

  it('the explanation of what a Family\'s watching does is under the switch', async () => {
    show([person(1, 'Мама'), family(7, 'Семья')])
    const sheet = await openEdit('Мама')
    expect(within(sheet).getByText(/Что смотрят под «Семьёй», запишется и участникам/)).toBeInTheDocument()
  })
})

describe('Profiles: «Семья» and a child', () => {
  const kidHint = /Ребёнок сможет выбрать «Семью» на ТВ\. Задайте пароль или возрастной лимит/
  const kid = (over: Partial<User> = {}) => person(4, 'Сын', { isKid: true, maxRating: '12+', families: [7], ...over })

  it('a child in a Family with neither a password nor a limit: the notice', async () => {
    show([kid(), family(7, 'Семья')])
    const sheet = await openEdit('Семья')
    expect(within(sheet).getByText(kidHint)).toBeInTheDocument()
  })

  it('a limit softer than the child\'s keeps the notice; one as strict or stricter takes it away', async () => {
    show([kid(), family(7, 'Семья', { maxRating: '16+' })])
    expect(within(await openEdit('Семья')).getByText(kidHint)).toBeInTheDocument()
    vi.unstubAllGlobals()
    cleanup()
    show([kid(), family(7, 'Семья', { maxRating: '12+' })])
    expect(within(await openEdit('Семья')).queryByText(kidHint)).toBeNull()
    vi.unstubAllGlobals()
    cleanup()
    show([kid(), family(7, 'Семья', { maxRating: '6+' })])
    expect(within(await openEdit('Семья')).queryByText(kidHint)).toBeNull()
  })

  it('a child with no limit of its own counts as 12+', async () => {
    show([kid({ maxRating: null }), family(7, 'Семья', { maxRating: '12+' })])
    expect(within(await openEdit('Семья')).queryByText(kidHint)).toBeNull()
    vi.unstubAllGlobals()
    cleanup()
    show([kid({ maxRating: null }), family(7, 'Семья', { maxRating: '16+' })])
    expect(within(await openEdit('Семья')).getByText(kidHint)).toBeInTheDocument()
  })

  it('a password takes the notice away, whatever the limit', async () => {
    show([kid(), family(7, 'Семья', { hasPassword: true })])
    expect(within(await openEdit('Семья')).queryByText(kidHint)).toBeNull()
  })

  it('no child among the members: no notice (a child that is in another Family does not count)', async () => {
    show([kid({ families: [8] }), person(1, 'Мама', { families: [7] }), family(7, 'Семья'), family(8, 'Дача', { hasPassword: true })])
    expect(within(await openEdit('Семья')).queryByText(kidHint)).toBeNull()
  })

  it('the notice follows what the sheet is set to before it is saved', async () => {
    show([kid(), family(7, 'Семья')])
    const sheet = await openEdit('Семья')
    expect(within(sheet).getByText(kidHint)).toBeInTheDocument()
    await userEvent.type(within(sheet).getByLabelText('Пароль'), 'секрет')
    expect(within(sheet).queryByText(kidHint)).toBeNull()
  })
})

describe('Profiles: the members in a Family\'s own sheet', () => {
  const people = () => [
    person(1, 'Daria', { isAdmin: true }),
    person(2, 'Павел'),
    person(3, 'Кирилл', { isKid: true, maxRating: '12+' }),
    family(7, 'Дача'),
    person(8, 'Гостиная', { ownerId: 1 }),
    person(9, 'checker', { service: true }),
  ]

  async function openNewFamily() {
    await screen.findByText('Daria')
    await userEvent.click(screen.getByRole('button', { name: 'Добавить' }))
    await userEvent.click(screen.getByRole('menuitem', { name: 'Профиль «Семья»' }))
    return screen.findByRole('dialog', { name: 'Профиль «Семья»' })
  }
  const state = (sheet: HTMLElement, name: string) => within(sheet).getByRole('switch', { name }).getAttribute('aria-checked')
  const members = (sheet: HTMLElement) => within(sheet).getByRole('region', { name: 'Участники' })

  it('new Family lists every person with a switch, all off', async () => {
    show(people())
    const sheet = await openNewFamily()
    const rows = within(members(sheet)).getAllByRole('listitem')
    // each row: the avatar (its initial, hidden from readers), the name, the role under it, the switch
    expect(rows.map((li) => li.textContent)).toEqual(['DDariaАдминистратор', 'ППавелС паролем', 'ККириллДетский · до 12+'])
    for (const name of ['Daria', 'Павел', 'Кирилл']) expect(state(sheet, name)).toBe('false')
    expect(within(sheet).queryByText('Пока никого — добавьте в листе профиля')).toBeNull()
    // not a Family, a managed account or a machine
    for (const name of ['Дача', 'Гостиная', 'checker']) expect(within(members(sheet)).queryByText(name)).toBeNull()
  })

  it('create then members: nothing is sent for a switch until «Создать»', async () => {
    const calls = show(people())
    const sheet = await openNewFamily()
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Daria' }))
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Павел' }))
    expect(state(sheet, 'Daria')).toBe('true')
    expect(state(sheet, 'Кирилл')).toBe('false')
    expect(calls).toHaveLength(0)
    await userEvent.click(within(sheet).getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(calls).toHaveLength(3))
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual(['POST /api/users', 'PUT /api/users/50/members/1', 'PUT /api/users/50/members/2'])
    expect(calls[0]!.body).toMatchObject({ name: 'Семья', family: true })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('edit applies only the diff', async () => {
    const calls = show([
      person(1, 'Daria', { isAdmin: true, families: [7] }),
      person(2, 'Павел', { families: [7] }),
      person(3, 'Кирилл', { isKid: true, maxRating: '12+' }),
      family(7, 'Дача'),
    ])
    const sheet = await openEdit('Дача')
    expect([state(sheet, 'Daria'), state(sheet, 'Павел'), state(sheet, 'Кирилл')]).toEqual(['true', 'true', 'false'])
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Павел' }))
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Кирилл' }))
    expect(calls).toHaveLength(0)
    await userEvent.click(within(sheet).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(calls).toHaveLength(3))
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual(['PATCH /api/users/7', 'DELETE /api/users/7/members/2', 'PUT /api/users/7/members/3'])
  })

  it('saving an edit with the switches as they were sends no member request', async () => {
    const calls = show([person(1, 'Daria', { families: [7] }), person(2, 'Павел'), family(7, 'Дача')])
    const sheet = await openEdit('Дача')
    await userEvent.click(within(sheet).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]).toMatchObject({ method: 'PATCH', url: '/api/users/7' })
  })

  it('member put fails keeps the sheet and retries: no second Family, only the missing member is sent', async () => {
    let down = true
    const calls = show(people(), { fail: (c) => down && c.method === 'PUT' && c.url.endsWith('/members/2') })
    const sheet = await openNewFamily()
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Daria' }))
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Павел' }))
    await userEvent.click(within(sheet).getByRole('button', { name: 'Создать' }))
    expect(await within(sheet).findByRole('alert')).toHaveTextContent('Нет связи с сервером')
    expect(screen.getByRole('dialog', { name: 'Профиль «Семья»' })).toBeInTheDocument()
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual(['POST /api/users', 'PUT /api/users/50/members/1', 'PUT /api/users/50/members/2'])
    // the switches are what the person set, and the sheet can be saved again
    expect([state(sheet, 'Daria'), state(sheet, 'Павел')]).toEqual(['true', 'true'])
    down = false
    calls.length = 0
    await userEvent.click(within(sheet).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual(['PATCH /api/users/50', 'PUT /api/users/50/members/2'])
    expect(calls[0]!.body).not.toHaveProperty('family')
  })

  it('the sheet cannot be closed while a save is in flight, so a member that then fails is not lost', async () => {
    let release!: () => void
    const gate = new Promise<void>((r) => (release = r))
    const last = (c: Call) => c.method === 'PUT' && c.url.endsWith('/members/2')
    const calls = show(people(), { fail: last, hold: (c) => (last(c) ? gate : undefined) })
    const sheet = await openNewFamily()
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Daria' }))
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Павел' }))
    await userEvent.click(within(sheet).getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(calls.some(last)).toBe(true))
    // the last member's request is out: neither «Отмена» nor Esc closes the sheet
    expect(within(sheet).getByRole('button', { name: 'Отмена' })).toBeDisabled()
    await userEvent.keyboard('{Escape}')
    expect(screen.getByRole('dialog', { name: 'Профиль «Семья»' })).toBeInTheDocument()
    release()
    expect(await within(sheet).findByRole('alert')).toHaveTextContent('Нет связи с сервером')
    expect(within(sheet).getByRole('button', { name: 'Отмена' })).toBeEnabled()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Отмена' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('closing the sheet after a half-done save reads the list again; closing an untouched one does not', async () => {
    const calls = show(people(), { fail: (c) => c.method === 'PUT' })
    const sheet = await openNewFamily()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Отмена' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const reads = calls.reads.filter((u) => u.endsWith('/api/users')).length
    expect(reads).toBe(1)
    const again = await openNewFamily()
    await userEvent.click(within(again).getByRole('switch', { name: 'Daria' }))
    await userEvent.click(within(again).getByRole('button', { name: 'Создать' }))
    await within(again).findByRole('alert')
    await userEvent.click(within(again).getByRole('button', { name: 'Отмена' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(calls.reads.filter((u) => u.endsWith('/api/users'))).toHaveLength(2))
  })

  it('kid notice follows the switches', async () => {
    show(people())
    const sheet = await openNewFamily()
    const notice = /Ребёнок сможет выбрать «Семью» на ТВ/
    expect(within(sheet).queryByText(notice)).toBeNull()
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Daria' }))
    expect(within(sheet).queryByText(notice)).toBeNull()
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Кирилл' }))
    expect(within(sheet).getByText(notice)).toBeInTheDocument()
    await userEvent.click(within(sheet).getByRole('switch', { name: 'Кирилл' }))
    expect(within(sheet).queryByText(notice)).toBeNull()
  })

  it('?add=family opens the new Family sheet, and the address is cleaned', async () => {
    show(people(), { entry: '/manage/profiles?add=family&x=1' })
    const sheet = await screen.findByRole('dialog', { name: 'Профиль «Семья»' })
    expect(within(sheet).getByLabelText('Имя')).toHaveValue('Семья')
    expect(within(members(sheet)).getAllByRole('listitem')).toHaveLength(3)
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent(/^\?x=1$/))
  })

  it('without ?add the sheet stays closed', async () => {
    show(people())
    await screen.findByText('Daria')
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})
