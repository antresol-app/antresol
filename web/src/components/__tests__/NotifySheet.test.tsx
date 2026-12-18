import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { setLanguagePref } from '../../i18n'
import { session } from '../../state/session'
import { NotifySheet } from '../NotifySheet'

const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })
const empty = {
  email: '',
  verified: false,
  episodes: false,
  available: false,
  requests: false,
  quietHours: true,
  lang: '',
  topics: ['episodes', 'available'],
  mailReady: true,
  publicLinks: true,
  bounced: false,
}

type Call = { url: string; method: string; body?: unknown }
let calls: Call[]
let state: typeof empty

beforeEach(() => {
  calls = []
  state = { ...empty }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
      calls.push({ url, method, body })
      if (url.endsWith('/verify')) return new Response(null, { status: 204 })
      if (url.includes('/api/me/push/devices/')) return url.endsWith('/gone') ? json({ error: 'Устройство не найдено' }, 404) : new Response(null, { status: 204 })
      if (url.endsWith('/confirm')) {
        if (body.code !== '123456') return json({ error: 'Неверный или устаревший код' }, 400)
        state = { ...state, verified: true }
        return json(state)
      }
      if (method === 'PUT') {
        state = { ...state, ...body, verified: body.email === state.email && state.verified }
        return json(state)
      }
      return json(state)
    }),
  )
})
afterEach(() => vi.unstubAllGlobals())

describe('NotifySheet', () => {
  it('everything is off at first; saves the address, the topics and the language', async () => {
    const onClose = vi.fn()
    render(<NotifySheet onClose={onClose} />)
    const episodes = await screen.findByRole('switch', { name: 'Новые серии сериалов, которые я смотрю' })
    expect(episodes).toHaveAttribute('aria-checked', 'false')
    expect(screen.getByRole('switch', { name: 'Появилось то, что я хотел посмотреть' })).toHaveAttribute('aria-checked', 'false')
    expect(screen.queryByRole('switch', { name: 'Загрузка завершилась / не удалась' })).toBeNull()
    expect(screen.getByRole('switch', { name: 'Не присылать ночью (22:00–08:00)' })).toHaveAttribute('aria-checked', 'true')
    await userEvent.type(screen.getByLabelText('Адрес почты'), 'anya@example.com')
    await userEvent.click(episodes)
    await userEvent.click(screen.getByRole('button', { name: 'Готово' }))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(screen.queryByRole('button', { name: 'Сохранить' })).toBeNull()
    const put = calls.filter((c) => c.method === 'PUT').at(-1)!
    expect(put.url).toBe('/api/me/notify')
    expect(put.body).toEqual({ email: 'anya@example.com', episodes: true, available: false, requests: false, quietHours: true, lang: 'ru' })
  })

  it('lists addon topics after the core ones, with their titles, and saves a flip of one', async () => {
    state = {
      ...empty,
      topics: ['episodes', 'available', 'requests', 'downloads'],
      addonTopics: [
        { addon: 'dl', topic: 'done', title: 'Готово', on: false },
        { addon: 'hello', topic: 'news', title: 'Новости', on: true },
      ],
    } as typeof empty
    render(<NotifySheet onClose={() => {}} />)
    const done = await screen.findByRole('switch', { name: 'Готово' })
    const names = screen.getAllByRole('switch').map((s) => s.getAttribute('aria-label') ?? s.textContent)
    const at = (n: string) => names.findIndex((x) => x?.includes(n))
    // after the core's, before the quiet hours; no row of a topic the core has no words for
    expect(at('Готово')).toBeGreaterThan(at('Появилось то, что я хотел посмотреть'))
    expect(at('Новости')).toBeGreaterThan(at('Готово'))
    expect(at('Не присылать ночью')).toBeGreaterThan(at('Новости'))
    expect(screen.getByRole('switch', { name: 'Новости' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getAllByRole('switch')).toHaveLength(6)
    await userEvent.click(done)
    await userEvent.click(screen.getByRole('button', { name: 'Готово' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
    const put = calls.filter((c) => c.method === 'PUT').at(-1)!
    expect((put.body as { addonTopics: unknown }).addonTopics).toEqual([
      { addon: 'dl', topic: 'done', on: true },
      { addon: 'hello', topic: 'news', on: true },
    ])
  })

  it('sends the verification letter and confirms the code', async () => {
    render(<NotifySheet onClose={() => {}} />)
    await userEvent.type(await screen.findByLabelText('Адрес почты'), 'anya@example.com')
    expect(screen.getByText(/Подтвердите адрес/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Отправить проверочное письмо' }))
    // the typed address is saved first, then the letter goes
    await waitFor(() => expect(calls.some((c) => c.url === '/api/me/notify/verify')).toBe(true))
    const i = calls.findIndex((c) => c.method === 'PUT')
    expect(i).toBeGreaterThanOrEqual(0)
    expect(i).toBeLessThan(calls.findIndex((c) => c.url === '/api/me/notify/verify'))
    const code = await screen.findByLabelText('Код из письма')
    await userEvent.type(code, '000000')
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Неверный или устаревший код')
    await userEvent.clear(code)
    await userEvent.type(code, '123456')
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    expect(await screen.findByText('Адрес подтверждён')).toBeInTheDocument()
  })

  it('says when the address refused a letter', async () => {
    state = { ...empty, email: 'gone@example.com', bounced: true }
    render(<NotifySheet onClose={() => {}} />)
    expect(await screen.findByText(/Письма на этот адрес не доходят/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Отправить проверочное письмо' })).toBeEnabled()
  })

  it('an administrator edits a kid’s; says when the server has no mail', async () => {
    state = { ...empty, topics: ['episodes', 'available', 'requests'], mailReady: false }
    render(<NotifySheet userId={7} name="Вася" onClose={() => {}} />)
    expect(await screen.findByRole('dialog', { name: 'Уведомления на почту: Вася' })).toBeInTheDocument()
    expect(await screen.findByText(/Почта сервера не настроена/)).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: 'Мои запросы одобрены / в медиатеке' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Отправить проверочное письмо' })).toBeDisabled()
    // a switch saves at once
    await userEvent.click(screen.getByRole('switch', { name: 'Мои запросы одобрены / в медиатеке' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'PUT' && c.url === '/api/users/7/notify')).toBe(true))
  })

  it('the missing public address is the admin\'s business: a profile does not see it', async () => {
    state = { ...empty, publicLinks: false }
    session.reset()
    render(<NotifySheet onClose={() => {}} />)
    await screen.findByRole('switch', { name: 'Новые серии сериалов, которые я смотрю' })
    expect(screen.queryByText(/VAULT_PUBLIC_URL/)).toBeNull()
  })


  describe('Telegram', () => {
    const linked = {
      ...empty,
      email: 'anya@example.com',
      verified: true,
      emailOn: true,
      telegramOn: true,
      telegramReady: true,
      telegramBot: 'home_bot',
      telegramLinked: true,
      telegramName: '@anya',
    }

    it('a connected chat and an address: a switch for each channel, saved with the topics', async () => {
      state = linked as typeof empty
      render(<NotifySheet onClose={() => {}} />)
      const tg = await screen.findByRole('switch', { name: 'Присылать в Telegram' })
      expect(screen.getByText('Подключено: @anya')).toBeInTheDocument()
      expect(screen.getByRole('switch', { name: 'Присылать на почту' })).toHaveAttribute('aria-checked', 'true')
      await userEvent.click(tg)
      await userEvent.click(screen.getByRole('button', { name: 'Готово' }))
      await waitFor(() => expect(calls.some((c) => c.method === 'PUT')).toBe(true))
      expect(calls.filter((c) => c.method === 'PUT').at(-1)!.body).toMatchObject({ emailOn: true, telegramOn: false, email: 'anya@example.com' })
    })

    it('mail has no switch of its own until there is a choice (no Telegram, mail still on)', async () => {
      state = { ...linked, telegramLinked: false, telegramName: '' } as typeof empty
      render(<NotifySheet onClose={() => {}} />)
      expect(await screen.findByRole('button', { name: 'Подключить Telegram' })).toBeInTheDocument()
      expect(screen.queryByRole('switch', { name: 'Присылать на почту' })).toBeNull()
    })

    it('mail turned off stays switchable, so it cannot be lost with Telegram gone', async () => {
      state = { ...linked, telegramLinked: false, emailOn: false } as typeof empty
      render(<NotifySheet onClose={() => {}} />)
      expect(await screen.findByRole('switch', { name: 'Присылать на почту' })).toHaveAttribute('aria-checked', 'false')
    })

    it('no Telegram where the server has no bot', async () => {
      state = { ...empty, telegramReady: false } as typeof empty
      render(<NotifySheet onClose={() => {}} />)
      await screen.findByRole('switch', { name: 'Новые серии сериалов, которые я смотрю' })
      expect(screen.queryByText('Telegram')).toBeNull()
    })

    it('a kid’s settings, opened by an administrator, offer no Telegram', async () => {
      state = { ...empty, telegramReady: true, telegramBot: 'home_bot', topics: ['episodes', 'available', 'requests'] } as typeof empty
      render(<NotifySheet userId={7} name="Вася" onClose={() => {}} />)
      await screen.findByRole('switch', { name: 'Мои запросы одобрены / в медиатеке' })
      expect(screen.queryByRole('button', { name: 'Подключить Telegram' })).toBeNull()
      expect(screen.queryByText('Telegram')).toBeNull()
    })

    it('a chat still linked to a kid can be unlinked by the administrator', async () => {
      state = { ...empty, telegramReady: true, telegramBot: 'home_bot', telegramLinked: true, telegramName: '@papa', topics: ['episodes'] } as typeof empty
      const real = globalThis.fetch
      vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) === '/api/users/7/notify/telegram' && init?.method === 'DELETE') {
          calls.push({ url: String(input), method: 'DELETE' })
          state = { ...state, telegramLinked: false, telegramName: '' } as typeof empty
          return json(state)
        }
        return real(input, init)
      })
      render(<NotifySheet userId={7} name="Вася" onClose={() => {}} />)
      expect(await screen.findByText('Подключено: @papa')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Подключить Telegram' })).toBeNull()
      await userEvent.click(screen.getByRole('button', { name: 'Отвязать Telegram' }))
      await waitFor(() => expect(screen.queryByText('Подключено: @papa')).toBeNull())
      expect(calls.some((c) => c.url === '/api/users/7/notify/telegram' && c.method === 'DELETE')).toBe(true)
    })
  })
  describe('app notifications (push)', () => {
    const minutesAgo = (n: number) => new Date(Date.now() - n * 60_000).toISOString()
    const push = () => ({
      devices: [
        { kid: 'k1', name: 'iPhone Ани', model: 'iPhone 17', lastSeen: minutesAgo(5) },
        { kid: 'k2', name: '', model: 'Pixel 9', lastSeen: '2020-03-12T10:00:00Z' },
      ],
      topics: [
        { topic: 'episodes', title: 'Новые серии', on: true },
        { topic: 'requests', title: 'Запросы', on: true },
        { topic: 'server_health', title: 'Здоровье сервера', on: false },
      ],
    })
    const withPush = (p: unknown) => (state = { ...empty, topics: ['episodes', 'available'], push: p } as unknown as typeof empty)
    const puts = () => calls.filter((c) => c.method === 'PUT')

    it('no section without a device (no push at all, or none registered)', async () => {
      render(<NotifySheet onClose={() => {}} />)
      await screen.findByRole('switch', { name: 'Новые серии сериалов, которые я смотрю' })
      expect(screen.queryByText('Уведомления в приложениях')).toBeNull()
    })

    it('an empty device list hides the section too', async () => {
      withPush({ ...push(), devices: [] })
      render(<NotifySheet onClose={() => {}} />)
      await screen.findByRole('switch', { name: 'Новые серии сериалов, которые я смотрю' })
      expect(screen.queryByText('Уведомления в приложениях')).toBeNull()
      expect(screen.queryByRole('switch', { name: 'Здоровье сервера' })).toBeNull()
    })

    it('shows the topics as the server says them and the devices with their model and when they were seen', async () => {
      withPush(push())
      render(<NotifySheet onClose={() => {}} />)
      expect(await screen.findByRole('heading', { name: 'Уведомления в приложениях' })).toBeInTheDocument()
      expect(screen.getByRole('switch', { name: 'Новые серии' })).toHaveAttribute('aria-checked', 'true')
      expect(screen.getByRole('switch', { name: 'Здоровье сервера' })).toHaveAttribute('aria-checked', 'false')
      expect(screen.getByText('iPhone Ани')).toBeInTheDocument()
      expect(screen.getByText('iPhone 17 · был(а) 5 мин назад')).toBeInTheDocument()
      // a device its session has no name for: the app's name; an old sign-in: the date
      expect(screen.getByText('Pixel 9 · был(а) 12 марта 2020 г.')).toBeInTheDocument()
      expect(screen.getAllByRole('button', { name: /^Удалить устройство/ })).toHaveLength(2)
    })

    it('a switch saves the push topic it changed, and only that one', async () => {
      withPush(push())
      render(<NotifySheet onClose={() => {}} />)
      await userEvent.click(await screen.findByRole('switch', { name: 'Здоровье сервера' }))
      await userEvent.click(screen.getByRole('button', { name: 'Готово' }))
      await waitFor(() => expect(puts()).toHaveLength(1))
      expect(puts()[0]!.url).toBe('/api/me/notify')
      expect((puts()[0]!.body as { push: unknown }).push).toEqual({ topics: [{ topic: 'server_health', on: true }] })
      // the letters' own topics are not touched by it
      expect(puts()[0]!.body).toMatchObject({ episodes: false })
    })

    it('a switch turned and turned back before the first save answers still reaches the server as the screen shows it', async () => {
      withPush(push())
      const real = globalThis.fetch
      let release: () => void = () => {}
      const held = new Promise<void>((r) => (release = r))
      const sent: { push?: { topics: { topic: string; on: boolean }[] } }[] = []
      vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
        if (String(input) === '/api/me/notify' && init?.method === 'PUT') {
          sent.push(JSON.parse(String(init.body)))
          // only the first answer waits
          if (sent.length === 1) await held
        }
        return real(input, init)
      })
      render(<NotifySheet onClose={() => {}} />)
      const health = await screen.findByRole('switch', { name: 'Здоровье сервера' })
      await userEvent.click(health)
      await userEvent.click(health)
      await waitFor(() => expect(sent).toHaveLength(2))
      release()
      expect(sent[0]!.push).toEqual({ topics: [{ topic: 'server_health', on: true }] })
      // back to what the server had, yet it was changed since: the save says so
      expect(sent[1]!.push).toEqual({ topics: [{ topic: 'server_health', on: false }] })
      expect(health).toHaveAttribute('aria-checked', 'false')
    })

    it('a save of something else does not carry the push topics', async () => {
      withPush(push())
      render(<NotifySheet onClose={() => {}} />)
      await userEvent.click(await screen.findByRole('switch', { name: 'Не присылать ночью (22:00–08:00)' }))
      await userEvent.click(screen.getByRole('button', { name: 'Готово' }))
      await waitFor(() => expect(puts()).toHaveLength(1))
      expect(puts()[0]!.body).not.toHaveProperty('push')
    })

    it('«Удалить» lets the device go and it leaves the list; the last one takes the section with it', async () => {
      withPush(push())
      render(<NotifySheet onClose={() => {}} />)
      await userEvent.click(await screen.findByRole('button', { name: 'Удалить устройство: iPhone Ани' }))
      await waitFor(() => expect(screen.queryByText('iPhone Ани')).toBeNull())
      expect(calls.some((c) => c.method === 'DELETE' && c.url === '/api/me/push/devices/k1')).toBe(true)
      expect(screen.getByText(/Pixel 9/)).toBeInTheDocument()
      await userEvent.click(screen.getByRole('button', { name: /^Удалить устройство/ }))
      await waitFor(() => expect(screen.queryByText('Уведомления в приложениях')).toBeNull())
      expect(calls.filter((c) => c.method === 'DELETE').map((c) => c.url)).toEqual(['/api/me/push/devices/k1', '/api/me/push/devices/k2'])
    })

    it('says so when the device could not be removed, and keeps it', async () => {
      withPush({ ...push(), devices: [{ kid: 'gone', name: 'iPad', model: '', lastSeen: minutesAgo(1) }] })
      render(<NotifySheet onClose={() => {}} />)
      await userEvent.click(await screen.findByRole('button', { name: 'Удалить устройство: iPad' }))
      expect(await screen.findByRole('alert')).toHaveTextContent('Устройство не найдено')
      expect(screen.getByText('iPad')).toBeInTheDocument()
    })

    it('a kid’s, opened by an administrator: the topics are saved for the kid, the devices are only shown', async () => {
      withPush(push())
      render(<NotifySheet userId={7} name="Вася" onClose={() => {}} />)
      expect(await screen.findByText('iPhone Ани')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /^Удалить устройство/ })).toBeNull()
      await userEvent.click(screen.getByRole('switch', { name: 'Запросы' }))
      await waitFor(() => expect(puts()).toHaveLength(1))
      expect(puts()[0]!.url).toBe('/api/users/7/notify')
      expect((puts()[0]!.body as { push: unknown }).push).toEqual({ topics: [{ topic: 'requests', on: false }] })
    })

    it('english', async () => {
      setLanguagePref('en') // the suite hands the next test Russian again
      withPush({ ...push(), devices: [{ kid: 'k1', name: 'Ann’s iPhone', model: 'iPhone 17', lastSeen: minutesAgo(5) }] })
      render(<NotifySheet onClose={() => {}} />)
      expect(await screen.findByRole('heading', { name: 'App notifications' })).toBeInTheDocument()
      expect(screen.getByText('iPhone 17 · last seen 5 min ago')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Remove device: Ann’s iPhone' })).toHaveTextContent('Remove')
    })
  })
  describe('right away (an invitation to watch together, a kid’s request, server trouble)', () => {
    const topics = [
      { topic: 'episodes', title: 'Новые серии', on: true },
      { topic: 'together', title: 'Смотреть вместе', on: true },
      { topic: 'request_pending', title: 'Запросы детей', on: true },
    ]
    const instant = (p: Record<string, unknown>) =>
      (state = { ...empty, instantTopics: ['together', 'request_pending'], push: { devices: [], topics }, telegramReady: true, telegramBot: 'home_bot', ...p } as unknown as typeof empty)
    const section = () => screen.queryByRole('heading', { name: 'Сразу, без ожидания' })

    it('without push, with Telegram linked: they come to Telegram, nothing says push', async () => {
      instant({ telegramLinked: true, telegramOn: true, telegramName: '@anya' })
      render(<NotifySheet onClose={() => {}} />)
      expect(await screen.findByRole('heading', { name: 'Сразу, без ожидания' })).toBeInTheDocument()
      expect(screen.getByRole('switch', { name: 'Смотреть вместе' })).toHaveAttribute('aria-checked', 'true')
      expect(screen.getByRole('switch', { name: 'Запросы детей' })).toBeInTheDocument()
      expect(screen.getByText(/Приходят сразу в Telegram, а не раз в час\./)).toHaveTextContent('Приглашения смотреть вместе — даже ночью.')
      expect(screen.queryByText('Уведомления в приложениях')).toBeNull()
      expect(screen.queryByRole('switch', { name: 'Новые серии' })).toBeNull()
    })

    it('a switch saves the topic as push does', async () => {
      instant({ telegramLinked: true, telegramOn: true })
      render(<NotifySheet onClose={() => {}} />)
      await userEvent.click(await screen.findByRole('switch', { name: 'Смотреть вместе' }))
      await waitFor(() => expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(1))
      expect((calls.find((c) => c.method === 'PUT')!.body as { push: unknown }).push).toEqual({ topics: [{ topic: 'together', on: false }] })
    })

    it('a bot but no chat yet: says to connect Telegram', async () => {
      instant({})
      render(<NotifySheet onClose={() => {}} />)
      expect(await screen.findByText(/Подключите Telegram — и они будут приходить туда сразу\./)).toBeInTheDocument()
    })

    it('the chat turned off: says to turn it on', async () => {
      instant({ telegramLinked: true, telegramOn: false })
      render(<NotifySheet onClose={() => {}} />)
      expect(await screen.findByText(/Включите «Присылать в Telegram»/)).toBeInTheDocument()
    })

    it('with apps: they leave the apps’ section for their own, which names both', async () => {
      instant({ telegramLinked: true, telegramOn: true, push: { devices: [{ kid: 'k1', name: 'iPhone', model: '', lastSeen: '' }], topics } })
      render(<NotifySheet onClose={() => {}} />)
      expect(await screen.findByText(/Приходят сразу в приложения и в Telegram/)).toBeInTheDocument()
      expect(screen.getByRole('heading', { name: 'Уведомления в приложениях' })).toBeInTheDocument()
      expect(screen.getAllByRole('switch', { name: 'Смотреть вместе' })).toHaveLength(1)
      expect(screen.getByRole('switch', { name: 'Новые серии' })).toBeInTheDocument()
    })

    it('nothing could carry them (no bot, no app): no section', async () => {
      instant({ telegramReady: false })
      render(<NotifySheet onClose={() => {}} />)
      await screen.findByRole('switch', { name: 'Новые серии сериалов, которые я смотрю' })
      expect(section()).toBeNull()
    })
  })
})
