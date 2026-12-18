import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { resetTogetherConfig } from '../access'
import { TogetherButton } from '../TogetherButton'
import { json } from './fakes'

function Where() {
  const l = useLocation()
  return <p data-testid="where">{l.pathname + l.search}</p>
}

function stub(available: boolean) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.endsWith('/api/me/together/config')) return json({ available })
    if (url.includes('/api/me/together/people')) return json([{ id: 2, name: 'Саша', avatar: 'grad-2', isKid: false, ok: true }])
    if (url.endsWith('/api/me/together') && init?.method === 'POST') return json({ id: 9 })
    return json({})
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

const page = (extra: { line?: string; position?: number } = {}) =>
  render(
    <MemoryRouter initialEntries={['/item/7']}>
      <TogetherButton itemId={7} {...extra} />
      <Routes>
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  )

describe('TogetherButton', () => {
  beforeEach(() => resetTogetherConfig())
  afterEach(() => {
    resetTogetherConfig()
    vi.unstubAllGlobals()
  })

  it('isNotThereWhileTheVoiceServiceDoesNotAnswer', async () => {
    const fetchMock = stub(false)
    page()
    await waitFor(() => expect(fetchMock).toHaveBeenCalled())
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByRole('button', { name: 'Смотреть вместе' })).toBeNull()
  })

  it('theSheetNamesWhatIsOnAndWhereItGoesOnFrom', async () => {
    stub(true)
    page({ line: 'С1, Э5 · Хорошая жизнь · Миллиарды', position: 307 })
    await userEvent.click(await screen.findByRole('button', { name: 'Смотреть вместе' }))
    expect(await screen.findByText('С1, Э5 · Хорошая жизнь · Миллиарды')).toBeInTheDocument()
    expect(screen.getByText('с 5:07')).toBeInTheDocument()
  })

  it('asksWhomOpensTheSessionAndGoesToThePlayerInIt', async () => {
    const fetchMock = stub(true)
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Смотреть вместе' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Позвать: Саша' }))
    await userEvent.click(screen.getByRole('button', { name: 'Позвать (1)' }))
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent('/watch/7?together=9'))
    const create = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/api/me/together') && c[1]?.method === 'POST')!
    expect(JSON.parse(String(create[1]!.body))).toEqual({ itemId: 7, invite: [2] })
  })
})
