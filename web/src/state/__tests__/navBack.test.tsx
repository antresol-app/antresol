// A screen's way back in the top bar: the screen hands it over, the bar and the
// page frame read it, and it goes when the screen does. Without a shell nothing
// takes it and the screen is told to draw its own.
import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { NavBackProvider, useNavBack, useNavBackSlot, type NavBack } from '../navBack'

function Screen({ back }: { back: NavBack | null }) {
  const inBar = useNavBackSlot(back)
  return <p>{inBar ? 'in the bar' : 'own link'}</p>
}

function Bar() {
  const back = useNavBack()
  return <output>{back ? `${back.label} → ${back.to}` : 'brand'}</output>
}

describe('navBack', () => {
  it('the bar shows what the screen hands over, and the brand again when the screen goes', () => {
    const shell = (screen: React.ReactNode) => (
      <NavBackProvider>
        <Bar />
        {screen}
      </NavBackProvider>
    )
    const { rerender } = render(shell(<Screen back={{ to: '/manage', label: 'Настройки' }} />))
    expect(screen.getByRole('status')).toHaveTextContent('Настройки → /manage')
    expect(screen.getByText('in the bar')).toBeInTheDocument()
    rerender(shell(null))
    expect(screen.getByRole('status')).toHaveTextContent('brand')
  })

  it('follows a change of the screen’s way back', () => {
    const shell = (back: NavBack | null) => (
      <NavBackProvider>
        <Bar />
        <Screen back={back} />
      </NavBackProvider>
    )
    const { rerender } = render(shell({ to: '/manage', label: 'Настройки' }))
    rerender(shell({ to: '/settings', label: 'Settings' }))
    expect(screen.getByRole('status')).toHaveTextContent('Settings → /settings')
    rerender(shell(null))
    expect(screen.getByRole('status')).toHaveTextContent('brand')
    expect(screen.getByText('own link')).toBeInTheDocument()
  })

  it('a screen with no shell around it is told to draw its own link, and the bar has none', () => {
    render(<Screen back={{ to: '/manage', label: 'Настройки' }} />)
    expect(screen.getByText('own link')).toBeInTheDocument()
  })

  it('a screen with no way back (a wide window) is told so', () => {
    render(
      <NavBackProvider>
        <Screen back={null} />
      </NavBackProvider>,
    )
    expect(screen.getByText('own link')).toBeInTheDocument()
  })
})
