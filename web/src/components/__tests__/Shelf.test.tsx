import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import { Shelf } from '../Shelf'
import { card } from './fixtures'

describe('Shelf', () => {
  it('renders N cards with a title', () => {
    const cards = [1, 2, 3, 4, 5].map((i) => card(i))
    render(
      <MemoryRouter>
        <Shelf title="Недавно добавленные фильмы" cards={cards} />
      </MemoryRouter>,
    )
    const region = screen.getByRole('region', { name: 'Недавно добавленные фильмы' })
    expect(within(region).getAllByRole('listitem')).toHaveLength(5)
    expect(within(region).getByRole('link', { name: /Фильм 3/ })).toHaveAttribute('href', '/item/3')
  })

  it('draws progress 0.6 as a 60% wide bar', () => {
    render(
      <MemoryRouter>
        <Shelf title="Продолжить" variant="wide" cards={[card(7, { progress: 0.6 })]} />
      </MemoryRouter>,
    )
    const bar = screen.getByRole('progressbar')
    expect(bar).toHaveAttribute('aria-valuenow', '60')
    expect(within(bar).getByTestId('progress-fill')).toHaveStyle({ width: '60%' })
  })

  it('hides the progress bar when there is no progress', () => {
    render(
      <MemoryRouter>
        <Shelf title="Фильмы" cards={[card(1)]} />
      </MemoryRouter>,
    )
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
  })

  it("«Продолжить» of a Family: a member's card names whose place it is and where", () => {
    const viewer = { userId: 2, name: 'Anna', avatar: 'grad-1', positionMs: 43000 }
    render(
      <MemoryRouter>
        <Shelf
          title="Продолжить"
          variant="wide"
          cards={[card(1, { progress: 0.43, viewer }), card(2, { viewer: { ...viewer, positionMs: 0 } }), card(3, { progress: 0.2 })]}
        />
      </MemoryRouter>,
    )
    const lines = screen.getAllByTestId('card-viewer')
    expect(lines).toHaveLength(2) // the Family's own card has none
    expect(lines[0]).toHaveTextContent('Anna · 0:43')
    expect(lines[1]).toHaveTextContent(/^Anna$/) // not started: the card is the next episode
    expect(within(screen.getByRole('link', { name: /Фильм 3/ })).queryByTestId('card-viewer')).toBeNull()
  })

  describe('a member\'s card on a Family\'s «Продолжить»', () => {
    afterEach(() => vi.unstubAllGlobals())

    const Where = () => {
      const l = useLocation()
      return <p data-testid="where">{l.pathname + l.search}</p>
    }
    const open = (cards: ReturnType<typeof card>[], adopt: (url: string, body: string) => Response) => {
      const calls: string[] = []
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          calls.push(`${init?.method ?? 'GET'} ${String(input)} ${init?.body ?? ''}`)
          return adopt(String(input), String(init?.body ?? ''))
        }),
      )
      render(
        <MemoryRouter initialEntries={['/']}>
          <Routes>
            <Route path="/" element={<Shelf title="Продолжить" variant="wide" cards={cards} />} />
            <Route path="*" element={<Where />} />
          </Routes>
        </MemoryRouter>,
      )
      return calls
    }
    const viewer = { userId: 2, name: 'Anna', avatar: 'grad-1', positionMs: 43000 }
    const ok = () => new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })

    it("takes the member's place as the Family's own, then plays from it", async () => {
      const calls = open([card(7, { progress: 0.43, viewer })], ok)
      await userEvent.click(screen.getByRole('link', { name: /Фильм 7/ }))
      await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/watch/7?t=43'))
      expect(calls).toEqual(['POST /api/progress/7/adopt {"userId":2}'])
    })

    it('opens the title page when the place could not be taken', async () => {
      open([card(7, { viewer })], () => new Response('{}', { status: 500, headers: { 'Content-Type': 'application/json' } }))
      await userEvent.click(screen.getByRole('link', { name: /Фильм 7/ }))
      await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/item/7'))
    })

    it('a card with no place to take, and the Family\'s own, are plain links', async () => {
      const calls = open([card(7, { viewer: { ...viewer, positionMs: 0 } }), card(8, { progress: 0.2 })], ok)
      await userEvent.click(screen.getByRole('link', { name: /Фильм 8/ }))
      await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/item/8'))
      expect(calls).toEqual([])
    })
  })
})
