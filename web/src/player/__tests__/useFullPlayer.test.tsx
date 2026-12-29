import { describe, expect, it } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { RouterProvider, createMemoryRouter } from 'react-router'
import { useFullPlayer } from '../useFullPlayer'

let open: () => void
let close: () => void

function Page() {
  const p = useFullPlayer()
  open = p.openFull
  close = p.closeFull
  return <p>{p.full ? 'player' : 'page'}</p>
}

const mount = () => {
  const router = createMemoryRouter([{ path: '*', element: <Page /> }], { initialEntries: ['/music', '/music/album/3'], initialIndex: 1 })
  render(<RouterProvider router={router} />)
  return router
}

describe('useFullPlayer', () => {
  it('«Назад» closes the player and stays on the page', async () => {
    const router = mount()
    await act(async () => open())
    expect(screen.getByText('player')).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/music/album/3')
    await act(async () => router.navigate(-1))
    expect(screen.getByText('page')).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/music/album/3')
  })

  it('closing it steps back once, however often it is asked', async () => {
    const router = mount()
    await act(async () => open())
    await act(async () => {
      close()
      close()
    })
    expect(screen.getByText('page')).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/music/album/3')
    await act(async () => close())
    expect(router.state.location.pathname).toBe('/music/album/3')
  })
})
