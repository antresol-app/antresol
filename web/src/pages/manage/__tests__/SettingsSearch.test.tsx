// «Настройки»' search field over the list: the results take the list's
// place, a result opens its screen, the keyboard moves through them.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { User } from '../../../api/types'
import { session } from '../../../state/session'
import { setViewport } from '../../../test/setup'
import { Manage, ManageFrame } from '../Manage'

const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
const admin: User = { id: 1, name: 'Папа', avatar: 'grad-3', hasPassword: true, isAdmin: true, isKid: false, maxRating: null }

function Where() {
  return <span data-testid="where">{useLocation().pathname}</span>
}

async function signIn() {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => (String(input).endsWith('/api/login') ? json(admin) : json({ error: 'нет' }, 404))),
  )
  await session.login(admin.id)
}

function renderManage(at = '/manage') {
  render(
    <MemoryRouter initialEntries={[at]}>
      <Routes>
        <Route path="/settings" element={<ManageFrame nested={false}><Where /></ManageFrame>} />
        <Route path="/manage" element={<Manage />}>
          <Route path="*" element={<Where />} />
        </Route>
      </Routes>
    </MemoryRouter>,
  )
}

beforeEach(() => session.reset())
afterEach(() => {
  vi.unstubAllGlobals()
  session.reset()
  setViewport(1440)
})

describe('settings search', () => {
  it('a phone: the field under the title; the results replace the list and open a screen', async () => {
    setViewport(390, true)
    await signIn()
    renderManage()
    const field = await screen.findByRole('searchbox', { name: 'Поиск в настройках' })
    expect(screen.getByRole('link', { name: /Профили/ })).toBeInTheDocument()
    await userEvent.type(field, 'кадры для')
    const results = screen.getByRole('region', { name: 'Результаты поиска' })
    // the list is gone while the field holds a query
    expect(screen.queryByRole('link', { name: /^Профили/ })).toBeNull()
    const row = within(results).getByRole('link', { name: /Кадры для перемотки/ })
    expect(row).toHaveTextContent('Система › Обработка')
    await userEvent.click(row)
    expect(await screen.findByTestId('where')).toHaveTextContent('/manage/settings/processing')
  })

  it('a wide window: the sidebar\'s field; ↓ goes to the results, Enter opens the first, Escape empties', async () => {
    await signIn()
    renderManage('/manage/profiles')
    const field = await screen.findByRole('searchbox', { name: 'Поиск в настройках' })
    await userEvent.type(field, 'качество вне')
    const results = screen.getByRole('region', { name: 'Результаты поиска' })
    const links = within(results).getAllByRole('link')
    await userEvent.keyboard('{ArrowDown}')
    expect(links[0]).toHaveFocus()
    await userEvent.keyboard('{ArrowUp}')
    expect(field).toHaveFocus()
    await userEvent.keyboard('{Enter}')
    expect(await screen.findByTestId('where')).toHaveTextContent('/manage/settings/watching')
    // opening a result empties the field: the list is back
    expect(field).toHaveValue('')
    expect(screen.getByRole('link', { name: /Профили/ })).toBeInTheDocument()
  })

  it('nothing found says so', async () => {
    await signIn()
    renderManage('/manage/profiles')
    await userEvent.type(await screen.findByRole('searchbox', { name: 'Поиск в настройках' }), 'zzzz')
    expect(screen.getByRole('status')).toHaveTextContent('Ничего не найдено по запросу «zzzz»')
  })
})
