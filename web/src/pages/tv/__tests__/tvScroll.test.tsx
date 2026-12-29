// «ТВ» opens a chosen category at its top. «Сейчас играет», opened from the
// mini player over the page, is a step of the history too but not a category:
// the list stays where it was.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { RouterProvider, createMemoryRouter } from 'react-router'
import { useFullPlayer } from '../../../player/useFullPlayer'
import { Tv } from '../Tv'

const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }))

let player: ReturnType<typeof useFullPlayer>
function Page() {
  player = useFullPlayer()
  return <Tv />
}

afterEach(() => vi.restoreAllMocks())

describe('«ТВ» and the scroll', () => {
  it('goes to the top for another category, not for the player opened over the list', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(() => json({ channels: [], lastChannel: null, canManage: false, canCreate: false }))
    const scroll = vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
    // reached by «Назад» or a load: no PUSH behind it
    const router = createMemoryRouter([{ path: '/tv', element: <Page /> }], { initialEntries: ['/tv?f=fav'] })
    render(<RouterProvider router={router} />)
    await screen.findByRole('heading', { level: 1 })
    await act(async () => player.openFull())
    await act(async () => player.closeFull())
    await act(async () => player.openFull())
    expect(scroll).not.toHaveBeenCalled()
    await act(async () => player.closeFull())
    await act(async () => {
      await router.navigate('/tv?f=all')
    })
    expect(scroll).toHaveBeenCalledWith(0, 0)
  })
})
