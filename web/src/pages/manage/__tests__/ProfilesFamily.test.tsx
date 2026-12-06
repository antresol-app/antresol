// «Профили»: a «Семья» profile (the household's shared one), the «В Семье»
// switch on a person's profile and the list of members in the Family's card.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { User } from '../../../api/types'
import { Profiles } from '../Profiles'

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const person = (id: number, name: string, over: Partial<User> = {}) =>
  ({ id, name, avatar: 'grad-2', hasPassword: true, isAdmin: false, isKid: false, maxRating: null, isFamily: false, ...over }) as User
const family = (id: number, name: string, over: Partial<User> = {}) => person(id, name, { isFamily: true, hasPassword: false, ...over })

type Call = { method: string; url: string; body: unknown }

/** Shows «Профили» over `users`; every request that is not a read is kept in the returned list. */
function show(users: User[]) {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      if (method === 'GET') {
        if (url.endsWith('/api/users')) return json(users)
        if (url.endsWith('/api/screen-time/limited')) return json({ userIds: [], passwordless: [] })
        if (url.endsWith('/api/service-profiles')) return json([])
        return json({ error: 'нет' }, 404)
      }
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body
      calls.push({ method, url, body })
      if (url.endsWith('/api/users') && method === 'POST') return json({ id: 50, ...(body as object) }, 201)
      return new Response(null, { status: 204 })
    }),
  )
  render(
    <MemoryRouter>
      <Profiles />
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
    const rows = within(members).getAllByRole('listitem')
    expect(rows).toHaveLength(2)
    // each member: the avatar (its initial, hidden from readers), then the name
    expect(rows.map((li) => li.textContent)).toEqual(['ППапа', 'ССын'])
    expect(within(members).queryByText('Мама')).toBeNull()
    expect(within(members).queryByText('Бабушка')).toBeNull()
    for (const [name, on] of [['Мама', false], ['Папа', true], ['Бабушка', false], ['Сын', true]] as const) {
      await userEvent.click(screen.getByRole('button', { name: 'Отмена' }))
      const edit = await openEdit(name)
      expect(within(edit).getByRole('switch', { name: 'В Семье' })).toHaveAttribute('aria-checked', String(on))
    }
  })

  it('a Family without members says so', async () => {
    show([person(1, 'Мама'), family(7, 'Семья')])
    const sheet = await openEdit('Семья')
    const members = within(sheet).getByRole('region', { name: 'Участники' })
    expect(within(members).getByText('Пока никого — добавьте в листе профиля')).toBeInTheDocument()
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
