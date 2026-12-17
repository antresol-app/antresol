import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { TogetherSession } from '../../api/types'
import { session } from '../../state/session'
import { InviteBanner } from '../InviteBanner'
import { FakeEventSource, installEventSource, json } from './fakes'

const user = { id: 1, name: 'Мама', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: false, maxRating: null }
const invited = (id: number, title: string, status = 'invited'): TogetherSession => ({
  id,
  item: { id: 7, title, poster: '' },
  host: { id: 2, name: 'Саша', avatar: 'grad-2' },
  from: { id: 2, name: 'Саша', avatar: 'grad-2' },
  members: [
    { id: 2, name: 'Саша', avatar: 'grad-2', status: 'joined' },
    { id: 1, name: 'Мама', avatar: 'grad-1', status },
  ],
  state: { itemId: 7, position: 0, rate: 1, playing: false, atMs: 0, by: 2, seq: 1 },
  serverMs: 0,
})

function Where() {
  const l = useLocation()
  return <p data-testid="where">{l.pathname + l.search}</p>
}

describe('InviteBanner', () => {
  let source: ReturnType<typeof installEventSource>
  let sessions: TogetherSession[]
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input)
    if (url.endsWith('/api/login')) return json(user)
    if (url.endsWith('/api/me/together')) return json(sessions)
    return json({})
  })

  beforeEach(async () => {
    sessions = []
    fetchMock.mockClear()
    vi.stubGlobal('fetch', fetchMock)
    source = installEventSource()
    session.reset()
    await session.login(user.id)
    render(
      <MemoryRouter initialEntries={['/']}>
        <InviteBanner />
        <Routes>
          <Route path="*" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    )
  })
  afterEach(() => {
    session.reset()
    vi.unstubAllGlobals()
    FakeEventSource.all = []
  })

  const invite = (id = 5, title = 'Дюна') => act(() => source().emit('together.invited', { sessionId: id, userIds: [1], from: { id: 2, name: 'Саша', avatar: 'grad-2' }, item: { id: 7, title, poster: '' } }))

  it('showsWhoAsksAndWhatTitleWhenTheEventComes', async () => {
    expect(screen.queryByTestId('together-invite')).toBeNull()
    await invite()
    expect(screen.getByTestId('together-invite')).toHaveTextContent('Саша зовёт смотреть «Дюна»')
  })

  it('watchTakesThePlayerInTheSession', async () => {
    await invite(5)
    await userEvent.click(screen.getByRole('button', { name: 'Смотреть' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/watch/7?together=5')
    expect(screen.queryByTestId('together-invite')).toBeNull()
  })

  it('laterOnlyHidesTheBannerTheInvitationStandsOnTheServer', async () => {
    sessions = [invited(5, 'Дюна')]
    await invite(5)
    await userEvent.click(screen.getByRole('button', { name: 'Позже' }))
    expect(screen.queryByTestId('together-invite')).toBeNull()
    // nothing is declined, and a refresh of what stands does not bring the banner back to this page
    act(() => source().onopen?.())
    await waitFor(() => expect(fetchMock.mock.calls.filter((c) => String((c as unknown[])[0]).endsWith('/api/me/together')).length).toBeGreaterThan(0))
    expect(screen.queryByTestId('together-invite')).toBeNull()
    expect(fetchMock.mock.calls.some((c) => String((c as unknown[])[0]).endsWith('/decline'))).toBe(false)
  })

  it('whenTheStreamOpensTheInvitationsStillStandingAreAskedFor', async () => {
    sessions = [invited(5, 'Дюна'), invited(6, 'Чужое', 'joined'), invited(8, 'Отказано', 'declined')]
    act(() => source().onopen?.())
    expect(await screen.findByTestId('together-invite')).toHaveTextContent('«Дюна»')
    // only the one this profile is asked to
    expect(screen.queryByText(/Чужое|Отказано/)).toBeNull()
  })

  it('anEndedOrChangedSessionIsRefetchedAndTheBannerGoesWhenNoLongerAsked', async () => {
    await invite(5)
    expect(screen.getByTestId('together-invite')).toBeInTheDocument()
    sessions = []
    act(() => source().emit('together.ended', { sessionId: 5, userIds: [1] }))
    await waitFor(() => expect(screen.queryByTestId('together-invite')).toBeNull())
  })

  it('theNextInvitationWaitsItsTurn', async () => {
    await invite(5, 'Дюна')
    await invite(6, 'Матрица')
    expect(screen.getByTestId('together-invite')).toHaveTextContent('«Дюна»')
    await userEvent.click(screen.getByRole('button', { name: 'Позже' }))
    expect(screen.getByTestId('together-invite')).toHaveTextContent('«Матрица»')
  })
})
