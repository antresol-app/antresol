// «Смотреть» of a title outside the library with the server's offers: when
// they are asked, what the button and its list say, what a press starts (the
// best one, the viewer's own choice, today's run) and what a failed start
// leads to.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useEffect } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router'
import { ApiError } from '../../api/client'
import type { EpisodeSource, ItemDetail as Detail, RankedOffer, TitleEpisode, TitleOffers, User } from '../../api/types'
import type { EpisodePlay } from '../../components/episodes/episodeTypes'
import { ep, online as onlineSource } from '../../components/episodes/__tests__/fixtures'
import { registerAddon, resetAddonsForTests, type ItemAction, type WayOffer } from '../../addons/registry'
import { offerCaps, resetOffersForTests } from '../../state/offers'
import { session } from '../../state/session'
import { setViewport } from '../../test/setup'
import { MAX_TITLE_CHOICES, readTitleChoice, writeTitleChoice } from '../../state/titleChoice'
import { writeWatchWay } from '../../state/watchWay'
import { ItemDetail } from '../ItemDetail'
import { fromTitle } from '../titleDetail'
import { TitleActionRow, type TitleGuide } from '../TitleActionRow'

const adult: User = { id: 2, name: 'Мама', avatar: 'grad-3', hasPassword: false, isAdmin: false, isKid: false, maxRating: null }
const kid: User = { ...adult, id: 3, name: 'Вася', isKid: true, canRequest: true }
const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

const meta = (kind: 'movie' | 'series', tmdbId: number) =>
  fromTitle({ tmdbId, kind, title: kind === 'movie' ? 'Дюна' : 'Сёгун', year: 2021, poster: '', backdrop: '', overview: '', inLibrary: false, libraryItemId: null, genres: [], seasons: [] }, false)

const offer = (o: Partial<RankedOffer>): RankedOffer => ({
  addonId: 'alpha', label: 'Провайдер', way: 'watch', ref: 'r1', class: 2160, plays: 'yes', start: 'now', hdr: true, voice: 'Дубляж', ...o,
})
const best = offer({})
const second = offer({ addonId: 'beta', label: 'Онлайн', ref: 'r2', class: 1080, hdr: false })

/** The server: each POST takes the next answer (the last one again). */
let answers: (TitleOffers | 'never' | 'fail')[] = []
let asked: { url: string; body: { caps: unknown; season?: number; episode?: number } }[] = []
let continues: { tmdbKind: string; tmdbId: number }[] = []
let holdBack: ((r: Response) => void)[] = []

function stubServer(user: User) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/login')) return json(user)
      if (url.includes('/offers')) {
        asked.push({ url, body: JSON.parse(String(init?.body)) })
        const a = answers[Math.min(asked.length, answers.length) - 1] ?? { offers: [], more: false }
        if (a === 'never') return new Promise<Response>((r) => holdBack.push(r))
        if (a === 'fail') return json({ error: 'нет' }, 500)
        return json(a)
      }
      if (url.startsWith('/api/home')) return json({ hero: [], shelves: [{ id: 'continue', title: 'Продолжить', cards: continues }] })
      return json({})
    }),
  )
}

/** What the two addons' ways were run with. */
let ran: { way: string; offer?: WayOffer }[] = []
/** How a way takes an offer; default: it starts. */
let behave: Record<string, ItemAction['run']> = {}

function registerWays(o: { offers?: boolean } = {}) {
  for (const [id, name] of [
    ['alpha', 'Провайдер'],
    ['beta', 'Онлайн'],
  ] as const)
    registerAddon(id, {
      strings: { ru: { way: name }, en: {} },
      itemActions: [
        {
          label: 'way',
          icon: 'play',
          watchWay: true,
          ...(o.offers === false ? {} : { offerWay: 'watch' }),
          run: (item, close, wayOffer) => {
            ran.push({ way: id, offer: wayOffer })
            return behave[id]?.(item, close, wayOffer)
          },
        },
      ],
    })
}

const tick = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)))

async function page(o: { user?: User; guide?: TitleGuide; kind?: 'movie' | 'series'; ways?: boolean } = {}) {
  const user = o.user ?? adult
  stubServer(user)
  if (o.ways !== false) registerWays()
  await session.login(user.id)
  const kind = o.kind ?? 'movie'
  const tmdbId = kind === 'movie' ? 42 : 77
  const view = render(
    <MemoryRouter>
      <TitleActionRow item={meta(kind, tmdbId)} tmdbId={tmdbId} guide={o.guide} kidRequest={user.isKid ? { key: 'tmdb:42', allowed: true, request: null } : undefined} />
    </MemoryRouter>,
  )
  await tick(0)
  return view
}

const main = () => screen.getByRole('button', { name: /^(Смотреть|Продолжить)/ })
const press = async (el: HTMLElement) => {
  fireEvent.click(el)
  await tick(0)
}
const openList = () => press(screen.getByRole('button', { name: 'Другие способы просмотра' }))
const rowNames = () => screen.getAllByRole('menuitemradio').map((m) => m.getAttribute('aria-label') ?? m.textContent)

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  session.reset()
  resetAddonsForTests()
  resetOffersForTests()
  localStorage.clear()
  answers = []
  asked = []
  continues = []
  holdBack = []
  ran = []
  behave = {}
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('asking for offers', () => {
  it('asks 0.8 s after the page opened, with the device’s caps; the button names the best offer', async () => {
    answers = [{ offers: [best, second], more: false }]
    await page()
    expect(main()).toHaveTextContent(/^Смотреть$/)
    await tick(700)
    expect(asked).toHaveLength(0)
    await tick(200)
    expect(asked).toEqual([{ url: '/api/title/movie/42/offers', body: { caps: offerCaps() } }])
    expect(main()).toHaveTextContent('Смотреть4K HDR · Дубляж')
    await tick(5000)
    expect(asked).toHaveLength(1)
    // nothing was started or stored by itself
    expect(ran).toEqual([])
    expect(readTitleChoice(adult.id, 'movie', 42)).toBeNull()
  })

  it('asks again every 1.5 s while more is coming, for at most 20 s', async () => {
    answers = [{ offers: [second], more: true }]
    await page()
    await tick(800)
    expect(asked).toHaveLength(1)
    await tick(1500)
    expect(asked).toHaveLength(2)
    await tick(60_000)
    expect(asked.length).toBeGreaterThan(12)
    expect(asked.length).toBeLessThan(17)
  })

  it('does not ask while the page is hidden', async () => {
    const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    answers = [{ offers: [best], more: false }]
    await page()
    await tick(5000)
    expect(asked).toHaveLength(0)
    hidden.mockReturnValue(false)
    act(() => void document.dispatchEvent(new Event('visibilitychange')))
    await tick(0)
    expect(asked).toHaveLength(1)
  })

  it('keeps the answer 5 minutes', async () => {
    answers = [{ offers: [best], more: false }]
    const first = await page()
    await tick(900)
    first.unmount()
    const again = await page()
    expect(main()).toHaveTextContent('4K HDR · Дубляж')
    await tick(2000)
    expect(asked).toHaveLength(1)
    again.unmount()
    await tick(5 * 60_000)
    await page()
    await tick(900)
    expect(asked).toHaveLength(2)
  })

  it('a kid gets no list and nothing is asked', async () => {
    await page({ user: kid })
    await tick(3000)
    expect(asked).toHaveLength(0)
    expect(screen.queryByRole('button', { name: 'Другие способы просмотра' })).toBeNull()
  })

  it('ways without offerWay (an older bundle): nothing is asked, the button is as it was', async () => {
    stubServer(adult)
    registerWays({ offers: false })
    await page({ ways: false })
    await tick(3000)
    expect(asked).toHaveLength(0)
    await press(main())
    expect(ran).toEqual([{ way: 'alpha', offer: undefined }])
    await openList()
    expect(rowNames()).toEqual(['Провайдер', 'Онлайн'])
  })

  it('a title of the library is untouched: nothing is asked', async () => {
    const item: Partial<Detail> = { ...meta('movie', 42), id: 5, onServer: true, files: [], actions: { play: true, toDevice: false, watchNow: false, toServer: false } }
    stubServer(adult)
    const f = vi.mocked(fetch)
    const server = f.getMockImplementation()!
    f.mockImplementation(async (input, init) => (String(input).endsWith('/api/items/5') ? json(item) : server(input, init)))
    registerWays()
    await session.login(adult.id)
    render(
      <MemoryRouter initialEntries={['/item/5']}>
        <Routes>
          <Route path="/item/:id" element={<ItemDetail />} />
        </Routes>
      </MemoryRouter>,
    )
    await tick(3000)
    expect(main()).toHaveTextContent(/^Смотреть$/)
    expect(asked).toHaveLength(0)
  })
})

describe('the list behind the arrow', () => {
  it('one row an offer: picture, sound, source; a fetch says so; then «Озвучка и качество…»', async () => {
    answers = [
      {
        offers: [best, offer({ ref: 'r3', voice: undefined, dub: 'multi', hdr: false, start: 'prepare', label: 'Загрузки' }), second, offer({ ref: 'r4', addonId: 'beta', label: 'Онлайн', class: 0, voice: undefined, original: true, hdr: false }), offer({ ref: 'r5', addonId: 'none', label: 'Чужое' })],
        more: false,
      },
    ]
    await page()
    await tick(900)
    await openList()
    // the offer of an addon with no way here is left out
    expect(rowNames()).toEqual(['4K HDR, Дубляж, Провайдер', '4K, Многоголосый, нужно подготовить', '1080p, Дубляж, Онлайн', 'Оригинал, Онлайн'])
    expect(screen.getAllByRole('menuitemradio').map((m) => m.getAttribute('aria-checked'))).toEqual(['true', 'false', 'false', 'false'])
    expect(screen.getByRole('menuitem', { name: 'Озвучка и качество…' })).toBeInTheDocument()
  })

  it('offers that come while it is open are added below and nothing moves; reopened, it is in rank order', async () => {
    answers = [
      { offers: [second], more: true },
      { offers: [best, second], more: false },
    ]
    await page()
    await tick(800)
    await openList()
    expect(rowNames()).toEqual(['1080p, Дубляж, Онлайн'])
    await tick(1600)
    expect(rowNames()).toEqual(['1080p, Дубляж, Онлайн', '4K HDR, Дубляж, Провайдер'])
    fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' })
    await tick(300)
    await openList()
    expect(rowNames()).toEqual(['4K HDR, Дубляж, Провайдер', '1080p, Дубляж, Онлайн'])
  })

  it('one way: the arrow comes with the offers, and the button keeps its place', async () => {
    answers = [{ offers: [best], more: false }]
    registerAddon('alpha', {
      strings: { ru: { way: 'Провайдер' }, en: {} },
      itemActions: [{ label: 'way', icon: 'play', watchWay: true, offerWay: 'watch', run: () => undefined }],
    })
    await page({ ways: false })
    const button = main()
    expect(screen.queryByRole('button', { name: 'Другие способы просмотра' })).toBeNull()
    await tick(900)
    expect(screen.getByRole('button', { name: 'Другие способы просмотра' })).toBeInTheDocument()
    expect(main()).toBe(button)
  })

  it('a menu opened before any offer stays as it was until closed', async () => {
    answers = [{ offers: [best], more: false }]
    await page()
    await openList()
    expect(rowNames()).toEqual(['Провайдер', 'Онлайн'])
    await tick(900)
    expect(rowNames()).toEqual(['Провайдер', 'Онлайн'])
  })

  it('shows six rows at most', async () => {
    answers = [{ offers: Array.from({ length: 8 }, (_, i) => offer({ ref: `r${i}`, voice: `Голос ${i}` })), more: false }]
    await page()
    await tick(900)
    await openList()
    expect(rowNames()).toHaveLength(6)
  })

  it('a row plays that offer and is the choice for the title from then on', async () => {
    answers = [{ offers: [best, second], more: false }]
    const first = await page()
    await tick(900)
    await openList()
    await press(screen.getByRole('menuitemradio', { name: '1080p, Дубляж, Онлайн' }))
    expect(ran).toEqual([{ way: 'beta', offer: expect.objectContaining({ way: 'watch', ref: 'r2', voice: 'Дубляж' }) }])
    expect(readTitleChoice(adult.id, 'movie', 42)).toEqual({ offer: { addonId: 'beta', way: 'watch', voice: 'Дубляж', class: 1080, dynamic: '' } })
    expect(main()).toHaveTextContent('1080p · Дубляж')
    first.unmount()

    // the next visit: the ref is another, the row is the same
    resetOffersForTests()
    resetAddonsForTests()
    ran = []
    asked = []
    answers = [{ offers: [best, { ...second, ref: 'r2-new' }], more: false }]
    await page()
    await tick(900)
    expect(main()).toHaveTextContent('1080p · Дубляж')
    await press(main())
    expect(ran[0]).toMatchObject({ way: 'beta', offer: { ref: 'r2-new' } })
  })

  it('«Озвучка и качество…» shows the ways; one chosen there is the title’s choice', async () => {
    answers = [{ offers: [best, second], more: false }]
    await page()
    await tick(900)
    await openList()
    await press(screen.getByRole('menuitem', { name: 'Озвучка и качество…' }))
    expect(rowNames()).toEqual(['Провайдер', 'Онлайн'])
    await press(screen.getByRole('menuitemradio', { name: 'Онлайн' }))
    expect(ran).toEqual([{ way: 'beta', offer: undefined }])
    expect(readTitleChoice(adult.id, 'movie', 42)).toEqual({ way: 'beta:way' })
    // Play now runs that way, not the ranking, and names nothing
    expect(main()).toHaveTextContent(/^Смотреть$/)
    ran = []
    await press(main())
    expect(ran).toEqual([{ way: 'beta', offer: undefined }])
  })
})

describe('a press', () => {
  it('starts the best offer through the way of its addon', async () => {
    answers = [{ offers: [second, best], more: false }]
    await page()
    await tick(900)
    await press(main())
    expect(ran).toEqual([{ way: 'beta', offer: expect.objectContaining({ way: 'watch', ref: 'r2', caps: expect.objectContaining({ videoCodecs: expect.any(Array) }), fail: expect.any(Function) }) }])
    expect(readTitleChoice(adult.id, 'movie', 42)).toBeNull()
  })

  it('before the answer it asks at once and waits for it', async () => {
    answers = ['never']
    await page()
    await press(main())
    expect(asked).toHaveLength(1)
    expect(ran).toEqual([])
    expect(main()).toBeDisabled()
    await act(async () => holdBack[0]!(json({ offers: [best], more: false })))
    await tick(0)
    expect(ran[0]).toMatchObject({ way: 'alpha', offer: { ref: 'r1' } })
  })

  it('a server that never answers: today’s run in the end', async () => {
    answers = ['never']
    await page()
    await press(main())
    await tick(19_900)
    expect(ran).toEqual([])
    await tick(200)
    expect(ran).toEqual([{ way: 'alpha', offer: undefined }])
  })

  it('does not start a fetch while a stream may still come, but does at the end of the wait', async () => {
    const fetchFirst = offer({ ref: 'p', start: 'prepare' })
    answers = [
      { offers: [fetchFirst], more: true },
      { offers: [second, fetchFirst], more: false },
    ]
    await page()
    await tick(800)
    await press(main())
    expect(ran).toEqual([])
    await tick(1600)
    expect(ran[0]).toMatchObject({ offer: { ref: 'r2' } })
  })

  it('a fetch that stays the only answer starts once nothing more may come, and the wait says so', async () => {
    const fetch = offer({ ref: 'p', start: 'prepare' })
    answers = [...Array.from({ length: 4 }, () => ({ offers: [fetch], more: true })), { offers: [fetch], more: false }]
    await page()
    await tick(800)
    await press(main())
    await tick(2600)
    expect(ran).toEqual([])
    expect(main()).toHaveTextContent('Ищем лучший вариант…')
    await tick(6000)
    expect(ran).toEqual([expect.objectContaining({ offer: expect.objectContaining({ ref: 'p' }) })])
  })

  it('a stream that comes late is played, not the way used last', async () => {
    writeWatchWay(adult.id, 'alpha:way')
    continues = [{ tmdbKind: 'movie', tmdbId: 42 }]
    answers = [...Array.from({ length: 4 }, () => ({ offers: [], more: true })), { offers: [second], more: false }]
    await page()
    await tick(800)
    await press(main())
    await tick(8600)
    expect(ran).toEqual([{ way: 'beta', offer: expect.objectContaining({ ref: 'r2' }) }])
  })

  it('a title in «Продолжить» goes on with today’s run and names no offer', async () => {
    continues = [{ tmdbKind: 'movie', tmdbId: 42 }]
    answers = [{ offers: [second, offer({ class: 720 })], more: false }]
    await page()
    await tick(900)
    expect(main()).toHaveTextContent(/^Смотреть$/)
    await press(main())
    expect(ran).toEqual([{ way: 'alpha', offer: undefined }])
  })

  it('streams that fail give way until one plays, an addon that has not failed first', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    behave.beta = (_i, _c, o) => (o?.ref === 'b3' ? undefined : Promise.reject(new Error('boom')))
    behave.alpha = () => Promise.reject(new Error('boom'))
    answers = [
      { offers: [...['b1', 'b2'].map((ref) => offer({ addonId: 'beta', ref })), offer({ ref: 'a1' }), offer({ addonId: 'beta', ref: 'b3', class: 1080 }), offer({ ref: 'p', start: 'prepare' })], more: false },
    ]
    await page()
    await tick(900)
    await press(main())
    await tick(10)
    expect(ran.map((r) => r.offer?.ref)).toEqual(['b1', 'a1', 'b2', 'b3'])
  })

  describe('when today’s run is a long fetch', () => {
    const fetch = offer({ ref: 'p', start: 'prepare' })
    beforeEach(() => writeWatchWay(adult.id, 'alpha:way'))

    it('a started title plays what streams instead', async () => {
      continues = [{ tmdbKind: 'movie', tmdbId: 42 }]
      answers = [{ offers: [fetch, second], more: false }]
      await page()
      await tick(900)
      expect(main()).toHaveTextContent(/1080p/)
      await press(main())
      expect(ran).toEqual([{ way: 'beta', offer: expect.objectContaining({ ref: 'r2' }) }])
    })

    it('a started title pressed before the answer waits for it', async () => {
      continues = [{ tmdbKind: 'movie', tmdbId: 42 }]
      answers = [{ offers: [fetch, second], more: false }]
      await page()
      await press(main())
      await tick(100)
      expect(ran).toEqual([{ way: 'beta', offer: expect.objectContaining({ ref: 'r2' }) }])
    })

    it('a started title its way offers nothing for plays what streams', async () => {
      continues = [{ tmdbKind: 'movie', tmdbId: 42 }]
      answers = [{ offers: [second], more: false }]
      await page()
      await tick(900)
      await press(main())
      expect(ran).toEqual([{ way: 'beta', offer: expect.objectContaining({ ref: 'r2' }) }])
    })

    it('a started title takes the stream there is, while its way offers nothing and more may come', async () => {
      continues = [{ tmdbKind: 'movie', tmdbId: 42 }]
      answers = [{ offers: [], more: true }, { offers: [second], more: true }]
      await page()
      await press(main())
      await tick(1000)
      expect(ran).toEqual([])
      for (let i = 0; i < 8; i++) await tick(250) // 3 s after the press
      expect(ran).toEqual([{ way: 'beta', offer: expect.objectContaining({ ref: 'r2' }) }])
    })

    it('a wait for the habit’s voice that never comes ends with the stream there is', async () => {
      continues = [{ tmdbKind: 'series', tmdbId: 77 }]
      answers = [{ offers: [second], more: true, habit: { voice: 'LostFilm', here: true } }]
      await page({ kind: 'series', guide: { episodes: [], choice: null } })
      await tick(900)
      await press(main())
      await tick(5000)
      expect(ran).toEqual([])
      for (let i = 0; i < 70; i++) await tick(250)
      expect(ran).toEqual([{ way: 'beta', offer: expect.objectContaining({ ref: 'r2' }) }])
    })

    it('a started title with nothing that streams goes on with it', async () => {
      continues = [{ tmdbKind: 'movie', tmdbId: 42 }]
      answers = [{ offers: [fetch], more: false }]
      await page()
      await tick(900)
      await press(main())
      expect(ran).toEqual([{ way: 'alpha', offer: undefined }])
    })

    it('a stream that fails does not lead to it', async () => {
      vi.spyOn(console, 'warn').mockImplementation(() => {})
      behave.beta = () => Promise.reject(new Error('boom'))
      answers = [{ offers: [second, fetch], more: false }]
      await page()
      await tick(900)
      await press(main())
      await tick(10)
      expect(ran.length).toBeGreaterThan(0)
      expect(ran.every((r) => r.way === 'beta')).toBe(true)
    })
  })

  const failures: [string, ItemAction['run']][] = [
    ['throws', () => {
      throw new Error('boom')
    }],
    ['rejects', () => Promise.reject(new Error('boom'))],
    ['calls fail', (_i, _c, o) => {
      function Failing() {
        useEffect(() => o!.fail(new Error('boom')), [])
        return null
      }
      return <Failing />
    }],
    ['draws an element that throws', () => {
      function Broken(): null {
        throw new Error('boom')
      }
      return <Broken />
    }],
  ]
  it.each(failures)('an offer whose way %s gives way to the next one', async (_name, run) => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    behave.alpha = run
    answers = [{ offers: [best, second], more: false }]
    await page()
    await tick(900)
    await press(main())
    await tick(50)
    expect(ran.map((r) => [r.way, r.offer?.ref])).toEqual([
      ['alpha', 'r1'],
      ['beta', 'r2'],
    ])
  })

  it('streams that fail while the offers still come: the next one is waited for, and the way used last, which offers none, is not run', async () => {
    writeWatchWay(adult.id, 'alpha:way')
    behave.beta = (_i, _c, o) => (o?.ref === 'late' ? undefined : Promise.reject(new Error('boom')))
    const late = offer({ ref: 'late', addonId: 'beta', voice: 'Late' })
    answers = [{ offers: [second], more: true }, { offers: [second], more: true }, { offers: [second, late], more: false }]
    await page()
    await tick(800)
    await press(main())
    for (let i = 0; i < 20; i++) await tick(250)
    expect(ran.map((r) => r.offer?.ref)).toEqual(['r2', 'late'])
  })

  it('and when none comes, the failure is said', async () => {
    writeWatchWay(adult.id, 'alpha:way')
    behave.beta = () => Promise.reject(new Error('boom'))
    answers = [{ offers: [second], more: true }, { offers: [second], more: false }]
    await page()
    await tick(800)
    await press(main())
    for (let i = 0; i < 20; i++) await tick(250)
    expect(ran.map((r) => r.way)).toEqual(['beta', 'beta'])
  })

  it('every stream fails: today’s run', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    const fails: ItemAction['run'] = (_i, _c, o) => (o ? Promise.reject(new Error('boom')) : undefined)
    behave = { alpha: fails, beta: fails }
    answers = [{ offers: [best, second, offer({ ref: 'r9', class: 720 })], more: false }]
    await page()
    await tick(900)
    await press(main())
    await tick(50)
    expect(ran.map((r) => r.offer?.ref)).toEqual(['r1', 'r2', 'r9', undefined])
    expect(main()).toBeEnabled()
  })

  const fetching = offer({ ref: 'slow', start: 'prepare', voice: 'Оригинал' })

  it('never falls into a fetch: the next stream is taken', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    behave.alpha = (_i, _c, o) => (o?.ref === 'r1' ? Promise.reject(new Error('boom')) : undefined)
    answers = [{ offers: [best, fetching, second], more: false }]
    await page()
    await tick(900)
    await press(main())
    await tick(50)
    expect(ran.map((r) => r.offer?.ref)).toEqual(['r1', 'r2'])
  })

  it('with only a fetch left: today’s run', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    behave.alpha = (_i, _c, o) => (o ? Promise.reject(new Error('boom')) : undefined)
    answers = [{ offers: [best, fetching], more: false }]
    await page()
    await tick(900)
    await press(main())
    await tick(50)
    expect(ran.map((r) => r.offer?.ref)).toEqual(['r1', undefined])
  })

  it('a row picked by hand that fails says so and starts nothing else', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    behave.beta = () => Promise.reject(new ApiError(502, 'Источник не отвечает'))
    answers = [{ offers: [best, second], more: false }]
    await page()
    await tick(900)
    await openList()
    await press(screen.getAllByRole('menuitemradio')[1]!)
    await tick(50)
    expect(ran.map((r) => r.offer?.ref)).toEqual(['r2'])
    expect(screen.getByRole('alert')).toHaveTextContent('Источник не отвечает')
    expect(main()).toBeEnabled()
  })

  it('no offers, or a failed ask: today’s run at once', async () => {
    answers = ['fail']
    await page()
    await tick(900)
    await press(main())
    expect(ran).toEqual([{ way: 'alpha', offer: undefined }])
  })
})

describe('a series’ next episode', () => {
  const own = fakePlayer()
  function fakePlayer(): EpisodePlay & { play: ReturnType<typeof vi.fn>; other: ReturnType<typeof vi.fn> } {
    return { play: vi.fn(), other: vi.fn(), node: null } as never
  }
  const source = (kind: string): EpisodeSource => ({ ...onlineSource('p', 'Voice'), kind: kind as EpisodeSource['kind'] })
  const guide = (episodes: TitleEpisode[], choice: NonNullable<TitleGuide>['choice'] = null): TitleGuide => ({ episodes, choice })

  beforeEach(() => {
    own.play.mockReset()
    own.other.mockReset()
  })
  const player = () => registerAddon('gamma', { episodeActions: [{ kinds: ['online'], use: () => own }] })

  it('asks for that episode and starts its offer', async () => {
    player()
    answers = [{ offers: [best], more: false }]
    await page({ kind: 'series', guide: guide([ep(2, { sources: [source('online')] })]) })
    await tick(900)
    expect(asked[0]!.body).toMatchObject({ season: 1, episode: 2 })
    expect(main()).toHaveTextContent('Смотреть С1, Э24K HDR · Дубляж')
    await press(main())
    expect(ran[0]).toMatchObject({ way: 'alpha', offer: { season: 1, episode: 2 } })
    expect(own.play).not.toHaveBeenCalled()
    await openList()
    await press(screen.getByRole('menuitem', { name: 'Озвучка и качество…' }))
    expect(own.other).toHaveBeenCalledTimes(1)
  })

  it('waits for the guide before asking', async () => {
    answers = [{ offers: [best], more: false }]
    await page({ kind: 'series' })
    await tick(3000)
    expect(asked).toHaveLength(0)
  })

  it('a series already watched in goes on with today’s run', async () => {
    player()
    answers = [{ offers: [best], more: false }]
    await page({ kind: 'series', guide: guide([ep(1, { watched: true, sources: [source('online')] }), ep(2, { sources: [source('online')] })]) })
    await tick(900)
    expect(main()).toHaveTextContent(/^Смотреть С1, Э2$/)
    await press(main())
    expect(own.play).toHaveBeenCalledTimes(1)
    expect(ran).toEqual([])
  })

  describe('a begun series with a habitual voice', () => {
    const inVoice = offer({ addonId: 'beta', label: 'Онлайн', ref: 'mine', class: 720, hdr: false, voice: 'Amedia', habit: true })
    const begun = (place?: number) => guide([ep(1, { watched: true, sources: [source('online')] }), ep(2, { positionSec: place, sources: [source('online')] })])

    it('the next episode starts in that voice, not with the guide’s pick', async () => {
      player()
      answers = [{ offers: [best, inVoice], more: false, habit: { voice: 'Amedia', here: true } }]
      await page({ kind: 'series', guide: begun() })
      await tick(900)
      await press(main())
      expect(ran).toMatchObject([{ way: 'beta', offer: { ref: 'mine', season: 1, episode: 2, byHand: false } }])
      expect(own.play).not.toHaveBeenCalled()
    })

    it('an episode begun in an addon goes on with that addon’s stream', async () => {
      player()
      answers = [{ offers: [best, inVoice], more: false }]
      const g = begun(20)!
      g.episodes[1]!.positionFrom = 'beta'
      await page({ kind: 'series', guide: g })
      await tick(900)
      await press(main())
      expect(ran).toMatchObject([{ way: 'beta', offer: { ref: 'mine' } }])
      expect(own.play).not.toHaveBeenCalled()
    })

    it('pressed before that addon answered: it is waited for, 2.5 s at most', async () => {
      player()
      answers = [{ offers: [best], more: true }]
      const g = begun(20)!
      g.episodes[1]!.positionFrom = 'beta'
      await page({ kind: 'series', guide: g })
      await tick(900)
      await press(main())
      await tick(2000)
      expect(own.play).not.toHaveBeenCalled()
      await tick(700)
      expect(own.play).toHaveBeenCalledTimes(1)
      expect(ran).toEqual([])
    })

    it('an episode already begun goes on where it was', async () => {
      player()
      answers = [{ offers: [best, inVoice], more: false, habit: { voice: 'Amedia', here: true } }]
      await page({ kind: 'series', guide: begun(300) })
      await tick(900)
      await press(main())
      expect(own.play).toHaveBeenCalledTimes(1)
      expect(ran).toEqual([])
    })
  })

  describe('an episode tapped in the guide', () => {
    const inVoice = offer({ addonId: 'beta', label: 'Онлайн', ref: 'mine', class: 720, hdr: false, voice: 'Amedia', habit: true })
    /** The title page itself, with the guide under the row. */
    async function whole(episodes: TitleEpisode[], choice: unknown = null) {
      stubServer(adult)
      const rest = globalThis.fetch
      vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        if (url.endsWith('/episodes')) return json({ title: { tmdbId: 77, kind: 'series', title: 'Сёгун' }, episodes })
        if (url.endsWith('/choice')) return json({ choice })
        if (url.endsWith('/api/title/series/77')) return json({ tmdbId: 77, kind: 'series', title: 'Сёгун', year: 2021, poster: '', backdrop: '', overview: '', inLibrary: false, libraryItemId: null, genres: [], seasons: [] })
        return rest(input, init)
      }))
      registerWays()
      player()
      await session.login(adult.id)
      render(
        <MemoryRouter initialEntries={['/title/series/77']}>
          <Routes>
            <Route path="/title/:kind/:tmdbId" element={<ItemDetail />} />
          </Routes>
        </MemoryRouter>,
      )
      await tick(50)
      await tick(50)
    }
    const row = (n: number) => screen.getByRole('button', { name: new RegExp(`^Смотреть: серия ${n}\\D`) })
    const three = [ep(1, { watched: true, sources: [source('online')] }), ep(2, { sources: [source('online')] }), ep(3, { sources: [source('online')] })]

    it('starts in the habitual voice, asked for that very episode', async () => {
      answers = [{ offers: [best, inVoice], more: false, habit: { voice: 'Amedia', here: true } }]
      await whole(three)
      await press(row(3))
      await tick(100)
      expect(asked.at(-1)!.body).toMatchObject({ season: 1, episode: 3 })
      expect(ran).toMatchObject([{ way: 'beta', offer: { ref: 'mine', season: 1, episode: 3 } }])
      expect(own.play).not.toHaveBeenCalled()
    })

    it('waits for the answer at most 2.5 s, its row saying so, then the guide plays its own pick', async () => {
      answers = ['never']
      await whole(three)
      await press(row(3))
      expect(row(3)).toHaveAttribute('aria-busy', 'true')
      expect(row(2)).not.toHaveAttribute('aria-busy')
      await tick(2400)
      expect(own.play).not.toHaveBeenCalled()
      await tick(200)
      expect(own.play).toHaveBeenCalledTimes(1)
      expect(own.play.mock.calls[0]![0]).toMatchObject({ number: 3 })
      expect(row(3)).not.toHaveAttribute('aria-busy')
    })

    it('a second tap on another episode takes the place of the first', async () => {
      answers = ['never']
      await whole(three)
      await press(row(3))
      await tick(1000)
      await press(row(2))
      await tick(2600)
      expect(own.play).toHaveBeenCalledTimes(1)
      expect(own.play.mock.calls[0]![0]).toMatchObject({ number: 2 })
    })

    it('a source chosen by hand plays at once', async () => {
      answers = [{ offers: [best, inVoice], more: false, habit: { voice: 'Amedia', here: true } }]
      await whole(three, { kind: 'online' })
      await press(row(3))
      expect(own.play).toHaveBeenCalledTimes(1)
      expect(ran).toEqual([])
    })

    it('one chosen by hand that does not start gives way to the best stream', async () => {
      own.play.mockRejectedValue(new Error('no'))
      answers = [{ offers: [inVoice], more: false }]
      await whole(three, { kind: 'online' })
      await press(row(3))
      await tick(1000)
      expect(own.play).toHaveBeenCalledTimes(1)
      expect(ran).toMatchObject([{ way: 'beta', offer: { ref: 'mine', season: 1, episode: 3 } }])
    })
  })

  describe('the source chosen in the guide does not start, nor another in its voice', () => {
    const now = offer({ addonId: 'beta', label: 'Онлайн', ref: 'other', class: 1080, hdr: false, start: 'now' })
    const chosen = () => guide([ep(1, { watched: true, sources: [source('online')] }), ep(2, { sources: [source('online')] })], { kind: 'online' })
    beforeEach(() => {
      own.play.mockRejectedValue(new Error('no'))
    })

    it('the best stream starts, whatever its voice', async () => {
      player()
      answers = [{ offers: [now], more: false }]
      await page({ kind: 'series', guide: chosen() })
      await tick(900)
      await press(main())
      await tick(1000)
      expect(own.play).toHaveBeenCalledTimes(1)
      expect(ran).toMatchObject([{ way: 'beta', offer: { ref: 'other', season: 1, episode: 2, byHand: false } }])
    })

    it('with no stream the failure is shown, once', async () => {
      player()
      answers = [{ offers: [], more: false }]
      await page({ kind: 'series', guide: chosen() })
      await tick(900)
      await press(main())
      await tick(3000)
      expect(own.play.mock.calls.map((c) => c[2].byHand)).toEqual([false, true])
      expect(ran).toEqual([])
      expect(main()).not.toHaveAttribute('aria-busy', 'true')
    })
  })

  it('a source chosen in the guide wins over the ranking', async () => {
    player()
    answers = [{ offers: [best], more: false }]
    await page({ kind: 'series', guide: guide([ep(2, { sources: [source('online')] })], { kind: 'online' }) })
    await tick(900)
    expect(main()).toHaveTextContent(/^Смотреть С1, Э2$/)
    await press(main())
    expect(own.play).toHaveBeenCalledTimes(1)
  })
})

describe('the caps and the stored choices', () => {
  it.each([
    ['an HDR screen', { high: true, standard: true }, true],
    ['a screen without HDR', { high: false, standard: true }, false],
    ['a browser that cannot be asked', { high: false, standard: false }, undefined],
  ])('says what %s shows', (_name, screenIs, hdr) => {
    window.matchMedia = ((q: string) => ({ matches: q.includes('high') ? screenIs.high : screenIs.standard })) as unknown as typeof window.matchMedia
    const caps = offerCaps({ videoCodecs: ['h264'], audioCodecs: ['aac'], containers: [] }, 'auto')
    setViewport(1440)
    expect(caps).toEqual({ videoCodecs: ['h264'], ...(hdr === undefined ? {} : { hdr }) })
  })

  it('the quality menu and the data saver limit the height; TS stays unsaid', () => {
    const player = { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: [], dvProfiles: [] }
    expect(offerCaps(player, 'auto')).toEqual({ videoCodecs: ['h264'], dvProfiles: [] })
    expect(offerCaps(player, '720')).toEqual({ videoCodecs: ['h264'], dvProfiles: [], maxHeight: 720 })
    expect(offerCaps({ ...player, maxHeight: 480 }, '1080').maxHeight).toBe(480)
  })

  it('keeps the newest choices only', () => {
    for (let i = 0; i <= MAX_TITLE_CHOICES; i++) writeTitleChoice(2, 'movie', i, { way: 'a:way' })
    expect(readTitleChoice(2, 'movie', 0)).toBeNull()
    expect(readTitleChoice(2, 'movie', MAX_TITLE_CHOICES)).toEqual({ way: 'a:way' })
    expect(readTitleChoice(3, 'movie', 1)).toBeNull()
  })
})

// A series whose habitual voice no offer has says so where the sound is named.
describe('the series’ habitual voice', () => {
  const other = offer({ ref: 'o', voice: 'Дубляж' })
  const lacking = { voice: 'Кубик в Кубе', here: false }
  const guide: TitleGuide = { episodes: [], choice: null }

  it('not here: the line names it and the voice that will play', async () => {
    answers = [{ offers: [other], more: false, habit: lacking }]
    await page({ kind: 'series', guide })
    await tick(900)
    expect(main()).toHaveTextContent('Смотреть4K HDR · «Кубик в Кубе» пока нет · Дубляж')
  })

  it('here, or a server that says nothing: the line is as it was', async () => {
    answers = [{ offers: [other], more: false, habit: { voice: 'Кубик в Кубе', here: true } }]
    await page({ kind: 'series', guide })
    await tick(900)
    expect(main()).toHaveTextContent(/^Смотреть4K HDR · Дубляж$/)
  })

  it('a begun series goes on with today’s run and only says what is missing', async () => {
    continues = [{ tmdbKind: 'series', tmdbId: 77 }]
    answers = [{ offers: [other], more: false, habit: lacking }]
    await page({ kind: 'series', guide })
    await tick(900)
    expect(main()).toHaveTextContent(/^Смотреть«Кубик в Кубе» пока нет$/)
  })

  it('tells the way whether the row was picked by hand', async () => {
    answers = [{ offers: [best, second], more: false }]
    await page()
    await tick(900)
    await press(main())
    expect(ran[0]!.offer!.byHand).toBe(false)
    await openList()
    await press(screen.getByRole('menuitemradio', { name: '1080p, Дубляж, Онлайн' }))
    expect(ran[1]!.offer!.byHand).toBe(true)
  })
})

// A live offer in the habit's voice plays while it downloads: «Смотреть» starts
// it, and the waiting screen offers the best stream instead.
describe('a live offer in the habit’s voice', () => {
  const habit = { voice: 'LostFilm', here: true }
  const mine = offer({ ref: 'live', start: 'prepare', live: true, habit: true, voice: 'LostFilm' })
  const online = offer({ addonId: 'beta', label: 'Онлайн', ref: 'net', class: 1080, hdr: false, voice: 'NewStudio' })
  const guide: TitleGuide = { episodes: [], choice: null }
  const begun = async (offers: RankedOffer[], o: { habit?: TitleOffers['habit']; more?: boolean } = {}) => {
    continues = [{ tmdbKind: 'series', tmdbId: 77 }]
    answers = [{ offers, more: o.more ?? false, habit: 'habit' in o ? o.habit : habit }]
    writeWatchWay(adult.id, 'beta:way') // today's run is the online way
    await page({ kind: 'series', guide })
    await tick(900)
  }

  it('starts by «Смотреть» even for a begun series whose way streams another voice', async () => {
    await begun([mine, online])
    expect(main()).toHaveTextContent('Смотреть4K HDR · LostFilm')
    await press(main())
    expect(ran).toHaveLength(1)
    expect(ran[0]).toMatchObject({ way: 'alpha', offer: { ref: 'live', byHand: false, instead: { label: 'Включить онлайн · NewStudio', voice: 'NewStudio' } } })
  })

  it('not live: today’s run goes on, and the line says the voice is not there', async () => {
    await begun([online, offer({ ref: 'slow', start: 'prepare', habit: true, voice: 'LostFilm' })], { habit: { voice: 'LostFilm', here: false } })
    expect(main()).toHaveTextContent(/^Смотреть«LostFilm» пока нет$/)
    await press(main())
    expect(ran).toEqual([{ way: 'beta', offer: undefined }])
  })

  it('a stream in that voice too: today’s run, as before', async () => {
    await begun([mine, { ...online, habit: true, voice: 'LostFilm' }])
    await press(main())
    expect(ran).toEqual([{ way: 'beta', offer: undefined }])
  })

  it('a server that says nothing of live or habit: today’s run', async () => {
    await begun([offer({ ref: 'old', start: 'prepare' }), online], { habit: undefined })
    await press(main())
    expect(ran).toEqual([{ way: 'beta', offer: undefined }])
  })

  it('waits for a stream to offer before it starts, at most 2.5 s', async () => {
    await begun([mine], { more: true })
    await press(main())
    expect(ran).toEqual([])
    await tick(2500)
    expect(ran[0]).toMatchObject({ way: 'alpha', offer: { ref: 'live' } })
    expect(ran[0]!.offer).not.toHaveProperty('instead')
  })

  it('a start that fails goes on to the streams', async () => {
    behave.alpha = () => Promise.reject(new Error('нет'))
    await begun([mine, online])
    await press(main())
    expect(ran.map((r) => r.offer?.ref)).toEqual(['live', 'net'])
  })

  it('«Включить онлайн» on the title page starts the stream; nothing switches by itself', async () => {
    await begun([mine, online])
    await press(main())
    await tick(60_000)
    expect(ran).toHaveLength(1)
    await act(async () => ran[0]!.offer!.instead!.start())
    expect(ran[1]).toMatchObject({ way: 'beta', offer: { ref: 'net', byHand: true } })
    expect(ran[1]!.offer).not.toHaveProperty('instead')
    expect(readTitleChoice(adult.id, 'series', 77)).toBeNull()
  })

  it('pressed in the player, it goes back and the title page starts the stream', async () => {
    function ToPlayer() {
      const navigate = useNavigate()
      useEffect(() => void navigate('/player'), [navigate])
      return null
    }
    behave.alpha = () => <ToPlayer />
    continues = [{ tmdbKind: 'series', tmdbId: 77 }]
    answers = [{ offers: [mine, online], more: false, habit }]
    stubServer(adult)
    registerWays()
    await session.login(adult.id)
    render(
      <MemoryRouter>
        <Routes>
          <Route path="/" element={<TitleActionRow item={meta('series', 77)} tmdbId={77} guide={guide} />} />
          <Route path="/player" element={<p>плеер</p>} />
        </Routes>
      </MemoryRouter>,
    )
    await tick(900)
    await press(main())
    expect(screen.getByText('плеер')).toBeInTheDocument()
    await act(async () => ran[0]!.offer!.instead!.start())
    await tick(0)
    expect(screen.queryByText('плеер')).toBeNull()
    expect(ran.map((r) => [r.way, r.offer?.ref])).toEqual([
      ['alpha', 'live'],
      ['beta', 'net'],
    ])
    await tick(5000)
    expect(ran).toHaveLength(2)
  })
})
