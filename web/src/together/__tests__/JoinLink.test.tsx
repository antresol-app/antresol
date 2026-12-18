import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { APP_WAIT_MS, TogetherJoin, TogetherLink, external, hasApp } from '../JoinLink'
import { json } from './fakes'

const IPHONE = 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1'
const DESKTOP = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36'

function Where() {
  const l = useLocation()
  return <p data-testid="where">{l.pathname + l.search}</p>
}

// the link's page, or (join) the joining one; anything else says where it is
function show(path: string, join = false) {
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        {join ? <Route path="/together/:id/join" element={<TogetherJoin />} /> : <Route path="/together/:id" element={<TogetherLink />} />}
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  )
}

const where = () => screen.getByTestId('where').textContent

describe('hasApp', () => {
  it('is a phone or a tablet', () => {
    expect(hasApp(IPHONE, 5)).toBe(true)
    expect(hasApp('Mozilla/5.0 (Linux; Android 15; Pixel 9) Mobile', 5)).toBe(true)
    expect(hasApp('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Version/18.0 Safari/605.1.15', 5)).toBe(true) // an iPad
    expect(hasApp('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Version/18.0 Safari/605.1.15', 0)).toBe(false)
    expect(hasApp(DESKTOP, 0)).toBe(false)
  })
})

describe('TogetherLink', () => {
  let open: ReturnType<typeof vi.spyOn>
  const asDevice = (ua: string) => vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(ua)
  beforeEach(() => {
    open = vi.spyOn(external, 'open').mockImplementation(() => undefined)
  })
  afterEach(() => {
    vi.restoreAllMocks()
    vi.useRealTimers()
  })

  it('joins in the browser at once on a computer', () => {
    asDevice(DESKTOP)
    show('/together/5')
    expect(open).not.toHaveBeenCalled()
    expect(where()).toBe('/together/5/join')
  })

  it('tries the app on a phone, then joins in the browser', () => {
    vi.useFakeTimers()
    asDevice(IPHONE)
    show('/together/5')
    expect(open).toHaveBeenCalledWith('antresol://together/5')
    expect(screen.getByRole('heading', { name: 'Открываем приложение…' })).toBeInTheDocument()
    act(() => vi.advanceTimersByTime(APP_WAIT_MS))
    expect(where()).toBe('/together/5/join')
  })

  it('stays when the app took the link', () => {
    vi.useFakeTimers()
    asDevice(IPHONE)
    show('/together/5')
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    act(() => vi.advanceTimersByTime(APP_WAIT_MS * 2))
    expect(screen.queryByTestId('where')).toBeNull()
    expect(screen.getByRole('heading', { name: 'Приглашение открыто в приложении' })).toBeInTheDocument()
  })

  it('offers both ways by hand', async () => {
    asDevice(IPHONE)
    show('/together/5')
    open.mockClear()
    await userEvent.click(screen.getByRole('button', { name: 'Открыть в приложении' }))
    expect(open).toHaveBeenCalledWith('antresol://together/5')
    await userEvent.click(screen.getByRole('button', { name: 'Смотреть в браузере' }))
    expect(where()).toBe('/together/5/join')
  })

  it('?web=1 does not try the app', () => {
    asDevice(IPHONE)
    show('/together/5?web=1')
    expect(open).not.toHaveBeenCalled()
    expect(where()).toBe('/together/5/join')
  })

  it('a link that is no session goes home', () => {
    asDevice(IPHONE)
    show('/together/abc')
    expect(open).not.toHaveBeenCalled()
    expect(where()).toBe('/')
  })
})

describe('TogetherJoin', () => {
  let status = 200
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    if (String(input).endsWith('/api/me/together/5')) {
      return status === 200 ? json({ id: 5, item: { id: 7, title: 'Дюна', poster: '' } }) : json({ error: 'нет' }, status)
    }
    return json({})
  })
  beforeEach(() => {
    status = 200
    vi.stubGlobal('fetch', fetchMock)
  })
  afterEach(() => vi.unstubAllGlobals())

  it('opens the session’s title in the player, joined', async () => {
    show('/together/5/join', true)
    expect(await screen.findByTestId('where')).toHaveTextContent('/watch/7?together=5')
  })

  it('says when the invitation no longer stands', async () => {
    status = 404
    show('/together/5/join', true)
    expect(await screen.findByRole('heading', { name: 'Приглашение больше не действует' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Главная' }))
    expect(where()).toBe('/')
  })

  it('offers to try again when the server failed', async () => {
    status = 500
    show('/together/5/join', true)
    const retry = await screen.findByRole('button', { name: 'Повторить' })
    status = 200
    await userEvent.click(retry)
    expect(await screen.findByTestId('where')).toHaveTextContent('/watch/7?together=5')
  })
})
