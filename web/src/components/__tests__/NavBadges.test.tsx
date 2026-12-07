// The counts addons put beside the navigation (navBadges): hidden at 0,
// capped at 99+, a link to the addon's page, and a count that throws takes
// only its own badge away.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { formatPercent } from '../../i18n'
import { session } from '../../state/session'
import { registerAddon, resetAddonsForTests, setAddonUser } from '../../addons/registry'
import { NavBadges } from '../NavBadges'
import { css, rule } from '../../ui/__tests__/cssRule'

const admin = { id: 1, name: 'Папа', avatar: 'grad-3', hasPassword: false, isAdmin: true, isKid: false, maxRating: null }
const kid = { ...admin, id: 3, name: 'Вася', isAdmin: false, isKid: true }

const json = (b: unknown) => new Response(JSON.stringify(b), { status: 200, headers: { 'Content-Type': 'application/json' } })

async function signIn(user: { id: number; isAdmin: boolean }) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => json(user)),
  )
  await session.login(user.id)
  act(() => setAddonUser({ isAdmin: user.isAdmin }))
}

const strings = { ru: { 'badge.label': 'В работе: {count}' }, en: { 'badge.label': 'In progress: {count}' } }

function renderBadges() {
  return render(
    <MemoryRouter>
      <NavBadges />
    </MemoryRouter>,
  )
}

describe('NavBadges', () => {
  beforeEach(() => session.reset())
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    session.reset()
    resetAddonsForTests()
  })

  it('a count of 0 is hidden', async () => {
    await signIn(admin)
    registerAddon('dl', { strings, navBadges: [{ to: 'list', icon: 'download', label: 'badge.label', useCount: () => 0 }] })
    renderBadges()
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })

  it('120 shows as 99+, links to the resolved path, the label takes the count', async () => {
    await signIn(admin)
    registerAddon('dl', { strings, navBadges: [{ to: 'list', icon: 'download', label: 'badge.label', useCount: () => 120 }] })
    renderBadges()
    const link = screen.getByRole('link', { name: 'В работе: 120' })
    expect(link).toHaveAttribute('href', '/addons/dl/list')
    expect(link.textContent).toBe('99+')
  })

  it('an app path stays as it is', async () => {
    await signIn(admin)
    registerAddon('dl', { navBadges: [{ to: '/manage', icon: 'download', label: 'plain', useCount: () => 3 }] })
    renderBadges()
    expect(screen.getByRole('link', { name: 'plain' })).toHaveAttribute('href', '/manage')
  })

  it('a throwing useCount renders nothing and keeps the other', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    await signIn(admin)
    registerAddon('bad', {
      navBadges: [
        {
          to: 'x',
          icon: 'download',
          label: 'bad',
          useCount: () => {
            throw new Error('boom')
          },
        },
      ],
    })
    registerAddon('dl', { strings, navBadges: [{ to: 'list', icon: 'download', label: 'badge.label', useCount: () => 2 }] })
    renderBadges()
    expect(screen.getAllByRole('link')).toHaveLength(1)
    expect(screen.getByRole('link', { name: 'В работе: 2' })).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('a kid gets no badge', async () => {
    await signIn(kid)
    registerAddon('dl', { navBadges: [{ to: 'list', icon: 'download', label: 'b', useCount: () => 5 }] })
    renderBadges()
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })
})

// useProgress (0..1): the glyph inside a progress ring; null or none, the plain glyph
describe('NavBadges progress ring', () => {
  beforeEach(() => session.reset())
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    session.reset()
    resetAddonsForTests()
  })

  const badge = (useProgress?: () => number | null, count = 2) => ({
    to: 'list',
    icon: 'download' as const,
    label: 'badge.label',
    useCount: () => count,
    ...(useProgress ? { useProgress } : {}),
  })
  const ring = () => screen.queryByRole('progressbar')
  const arc = () => document.querySelector('[data-arc]')!
  const glyph = () => [...document.querySelectorAll('a [data-icon]')].map((i) => i.getAttribute('data-icon'))

  it('an addon without useProgress keeps the plain glyph and no ring', async () => {
    await signIn(admin)
    registerAddon('dl', { strings, navBadges: [badge()] })
    renderBadges()
    expect(ring()).toBeNull()
    expect(glyph()).toEqual(['download'])
  })

  it('null (not known yet) is the plain glyph too', async () => {
    await signIn(admin)
    registerAddon('dl', { strings, navBadges: [badge(() => null)] })
    renderBadges()
    expect(ring()).toBeNull()
    expect(glyph()).toEqual(['download'])
  })

  it('64 % draws the arrow in a ring, a progressbar with its value, the link keeping its label and count', async () => {
    await signIn(admin)
    registerAddon('dl', { strings, navBadges: [badge(() => 0.64, 3)] })
    renderBadges()
    const bar = screen.getByRole('progressbar', { name: 'Прогресс' })
    expect(bar).toHaveAttribute('aria-valuenow', '64')
    expect(bar).toHaveAttribute('aria-valuetext', formatPercent(64))
    expect(arc().getAttribute('stroke-dasharray')).toBe('64 36')
    // the ring is the circle of the download glyph: the bare arrow stays inside it
    expect(glyph()).toEqual(['arrowDown'])
    const link = screen.getByRole('link', { name: 'В работе: 3' })
    expect(link).toContainElement(bar)
    expect(link.textContent).toBe('3')
  })

  it('0 is an empty ring (still a ring), 1 a closed one; outside 0..1 is clamped', async () => {
    await signIn(admin)
    let p: number | null = 0
    registerAddon('dl', { strings, navBadges: [badge(() => p)] })
    const { rerender } = renderBadges()
    const redraw = (v: number | null) => {
      p = v
      rerender(
        <MemoryRouter>
          <NavBadges />
        </MemoryRouter>,
      )
    }
    expect(ring()).toHaveAttribute('aria-valuenow', '0')
    expect(arc().getAttribute('stroke-dasharray')).toBe('0 100')
    redraw(1)
    expect(ring()).toHaveAttribute('aria-valuenow', '100')
    expect(arc().getAttribute('stroke-dasharray')).toBe('100 0')
    redraw(-0.5)
    expect(ring()).toHaveAttribute('aria-valuenow', '0')
    redraw(7)
    expect(ring()).toHaveAttribute('aria-valuenow', '100')
    // a nearly finished one never reads 100 early
    redraw(0.999)
    expect(ring()).toHaveAttribute('aria-valuenow', '99')
    // it follows the hook back to nothing known
    redraw(null)
    expect(ring()).toBeNull()
    expect(glyph()).toEqual(['download'])
  })

  it('a value that is no number (NaN, Infinity) is the plain glyph', async () => {
    await signIn(admin)
    registerAddon('dl', { strings, navBadges: [badge(() => Number.NaN), { ...badge(() => Number.POSITIVE_INFINITY), to: 'other' }] })
    renderBadges()
    expect(ring()).toBeNull()
    expect(glyph()).toEqual(['download', 'download'])
  })

  it('a glyph other than download is drawn as it is inside the ring', async () => {
    await signIn(admin)
    registerAddon('dl', { strings, navBadges: [{ ...badge(() => 0.5), icon: 'search' }] })
    renderBadges()
    expect(glyph()).toEqual(['search'])
    expect(ring()).toHaveAttribute('aria-valuenow', '50')
  })

  it('a throwing useProgress costs the ring only: the badge and its count stay, with the plain glyph', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    await signIn(admin)
    registerAddon('dl', {
      strings,
      navBadges: [
        badge(() => {
          throw new Error('boom')
        }, 4),
      ],
    })
    renderBadges()
    expect(screen.getByRole('link', { name: 'В работе: 4' })).toBeInTheDocument()
    expect(ring()).toBeNull()
    expect(glyph()).toEqual(['download'])
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('a count of 0 hides the badge, ring or not', async () => {
    await signIn(admin)
    registerAddon('dl', { strings, navBadges: [badge(() => 0.5, 0)] })
    renderBadges()
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
    expect(ring()).toBeNull()
  })

  // the pill neither grows nor moves its count when the ring comes and goes: one glyph box for both
  describe('the glyph box', () => {
    const link = () => screen.getByRole('link')
    const box = () => link().firstElementChild as HTMLElement

    it('is the same element in the ring, the plain and the failed state', async () => {
      vi.spyOn(console, 'warn').mockImplementation(() => {})
      vi.spyOn(console, 'error').mockImplementation(() => {})
      await signIn(admin)
      let state: 'ring' | 'plain' | 'throws' = 'ring'
      registerAddon('dl', {
        strings,
        navBadges: [
          badge(() => {
            if (state === 'throws') throw new Error('boom')
            return state === 'ring' ? 0.5 : null
          }),
        ],
      })
      const { rerender, unmount } = renderBadges()
      const ringBox = box().className
      expect(box().querySelector('[role="progressbar"]')).not.toBeNull()
      state = 'plain'
      rerender(
        <MemoryRouter>
          <NavBadges />
        </MemoryRouter>,
      )
      expect(box().className).toBe(ringBox)
      expect(box().querySelector('[role="progressbar"]')).toBeNull()
      expect(box().querySelector('[data-icon="download"]')).not.toBeNull()
      unmount()
      state = 'throws'
      renderBadges()
      expect(box().className).toBe(ringBox)
      expect(box().querySelector('[data-icon="download"]')).not.toBeNull()
    })

    it('is the ring\'s size in CSS (--icon-lg) and the ring is drawn that size, the plain glyph at --icon-md', async () => {
      await signIn(admin)
      registerAddon('dl', { strings, navBadges: [badge(() => 0.5)] })
      renderBadges()
      const size = (token: string) => Number(new RegExp(`${token}:\\s*(\\d+)px`).exec(css('design/tokens.css'))?.[1])
      const decl = rule('components/NavBadges.module.css', '.glyph')
      expect(decl).toMatch(/width:\s*var\(--icon-lg\)/)
      expect(decl).toMatch(/height:\s*var\(--icon-lg\)/)
      expect(Number(box().querySelector('[role="progressbar"] svg')!.getAttribute('width'))).toBe(size('--icon-lg'))
    })

    it('plain glyph: the same size as the glyph of a badge without a progress, centred in the box', async () => {
      await signIn(admin)
      registerAddon('dl', { strings, navBadges: [badge(() => null)] })
      const { unmount } = renderBadges()
      const withBox = box().querySelector('[data-icon="download"]')!.closest('svg')!.getAttribute('width')
      unmount()
      resetAddonsForTests()
      registerAddon('dl', { strings, navBadges: [badge()] })
      renderBadges()
      expect(box().tagName.toLowerCase()).toBe('svg')
      expect(box().getAttribute('width')).toBe(withBox)
    })

    it('a badge without a progress keeps its layout: no box round the glyph', async () => {
      await signIn(admin)
      registerAddon('dl', { strings, navBadges: [badge()] })
      renderBadges()
      expect(box().tagName.toLowerCase()).toBe('svg')
    })
  })
})

