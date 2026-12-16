import { describe, expect, it } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { TopNav } from '../TopNav'
import { NavBackProvider, useNavBackSlot } from '../../state/navBack'
import { setViewport } from '../../test/setup'
import { admin } from './fixtures'

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <TopNav user={admin} />
    </MemoryRouter>,
  )
}

/** A screen that hands its way back to the bar. */
function SettingsScreen() {
  useNavBackSlot({ to: '/manage', label: 'Настройки' })
  return null
}

describe('TopNav', () => {
  it('a phone screen’s way back stands in the brand’s place, the avatar stays on the right', () => {
    setViewport(390)
    render(
      <MemoryRouter initialEntries={['/manage/settings/processing']}>
        <NavBackProvider>
          <TopNav user={admin} />
          <SettingsScreen />
        </NavBackProvider>
      </MemoryRouter>,
    )
    const header = document.querySelector('header[data-top-bar]') as HTMLElement
    expect(within(header).getByRole('link', { name: 'Настройки' })).toHaveAttribute('href', '/manage')
    // it is a way back, not the page's own place in the navigation
    expect(within(header).getByRole('link', { name: 'Настройки' })).not.toHaveAttribute('aria-current')
    expect(within(header).queryByRole('link', { name: /Antresol/ })).toBeNull()
    expect(within(header).getByRole('button', { name: new RegExp(admin.name) })).toBeInTheDocument()
    setViewport(1440)
  })

  it('a wide window keeps the brand: its screens have the sidebar', () => {
    setViewport(1440)
    render(
      <MemoryRouter initialEntries={['/manage/settings/processing']}>
        <NavBackProvider>
          <TopNav user={admin} />
          <SettingsScreen />
        </NavBackProvider>
      </MemoryRouter>,
    )
    const header = document.querySelector('header[data-top-bar]') as HTMLElement
    expect(within(header).queryByRole('link', { name: 'Настройки' })).toBeNull()
    expect(within(header).getByRole('link', { name: /Antresol/ })).toBeInTheDocument()
  })

  it('highlights the active section', () => {
    setViewport(1440)
    renderAt('/movies')
    const nav = screen.getByRole('navigation', { name: 'Разделы' })
    expect(within(nav).getByRole('link', { name: 'Фильмы' })).toHaveAttribute('aria-current', 'page')
    expect(within(nav).getByRole('link', { name: 'Главная' })).not.toHaveAttribute('aria-current')
    expect(within(nav).getByRole('link', { name: 'Поиск' })).toBeInTheDocument()
    expect(screen.queryByTestId('tabbar')).not.toBeInTheDocument()
  })

  it('treats nested routes as part of their section', () => {
    setViewport(1440)
    renderAt('/series/42')
    expect(screen.getByRole('link', { name: 'Сериалы' })).toHaveAttribute('aria-current', 'page')
  })

  it('renders the bottom TabBar on a 600px wide screen', () => {
    setViewport(600)
    renderAt('/')
    const bar = screen.getByTestId('tabbar')
    expect(within(bar).getByRole('link', { name: 'Главная' })).toHaveAttribute('aria-current', 'page')
    expect(screen.queryByTestId('topnav-pill')).not.toBeInTheDocument()
    setViewport(1440)
  })

  it('a phone has five tabs: «Медиа» holds Музыка and Книги and leads to the one open last', () => {
    setViewport(390)
    const { unmount } = renderAt('/books/12')
    const bar = screen.getByTestId('tabbar')
    expect(within(bar).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Главная', 'Фильмы', 'Сериалы', 'ТВ', 'Медиа'])
    expect(within(bar).getByRole('link', { name: 'Медиа' })).toHaveAttribute('aria-current', 'page')
    unmount()
    renderAt('/')
    expect(within(screen.getByTestId('tabbar')).getByRole('link', { name: 'Медиа' })).toHaveAttribute('href', '/books')
    localStorage.clear()
    setViewport(1440)
  })
})
