// A kid's «ТВ» is empty when every channel is over its age: the page says what
// will appear, as the other empty pages of a kid profile do, and offers nothing.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { session } from '../../../state/session'
import { Tv } from '../Tv'

const KID = { id: 3, name: 'Соня', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: true, maxRating: '6+' }
const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }))

afterEach(() => {
  session.reset()
  vi.restoreAllMocks()
})

describe('«ТВ» with no channels on a kid profile', () => {
  it('says which channels will appear here', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation((input: RequestInfo | URL) =>
      String(input).endsWith('/api/login') ? json(KID) : json({ channels: [], lastChannel: null, canManage: false, canCreate: false }),
    )
    await session.login(KID.id)
    render(
      <MemoryRouter>
        <Tv />
      </MemoryRouter>,
    )
    expect(await screen.findByText('Здесь появятся каналы, подходящие по возрасту.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Новый канал' })).toBeNull()
  })
})
