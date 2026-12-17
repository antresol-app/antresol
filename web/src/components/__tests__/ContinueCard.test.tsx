// «Продолжить» as the TV apps draw it (owner round 12.12): the words over the
// art («▶ С1, Э2 · 48 мин», a film's «2 ч 11 мин», what is left of one under
// way), no words under the card, and the «•••» with the card's actions.
import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { Card as CardData } from '../../api/types'
import { ContinueCard, continueMeta, continueTitle } from '../ContinueCard'
import { card } from './fixtures'

const setWatched = vi.fn((_id: number, _w: boolean) => Promise.resolve())
const adoptProgress = vi.fn((_item: number, _user: number) => Promise.resolve())
vi.mock('../../api/client', async (original) => {
  const mod = await original<typeof import('../../api/client')>()
  return {
    ...mod,
    setWatched: (id: number, w: boolean) => setWatched(id, w),
    adoptProgress: (item: number, user: number) => adoptProgress(item, user),
  }
})

const episode = (over: Partial<CardData> = {}): CardData =>
  card(7, {
    kind: 'episode',
    title: 'Серия 2',
    subtitle: 'Мастер и Маргарита · Сезон 1, серия 2',
    seriesId: 4,
    season: 1,
    episode: 2,
    durationSec: 2880,
    ...over,
  })

describe('the words', () => {
  it('an episode: the show, «С1, Э2 · 48 мин»; under way, the time left', () => {
    expect(continueTitle(episode())).toBe('Мастер и Маргарита')
    expect(continueMeta(episode())).toBe('С1, Э2 · 48 мин')
    expect(continueMeta(episode({ progress: 0.25 }))).toBe('С1, Э2 · 36 мин')
  })

  it('a film: its length only; an older server without numbers keeps the subtitle’s words', () => {
    expect(continueMeta(card(1, { durationSec: 7860 }))).toBe('2 ч 11 мин')
    expect(continueMeta(card(1))).toBe('')
    expect(
      continueMeta(
        episode({
          season: undefined,
          episode: undefined,
          durationSec: undefined,
        }),
      ),
    ).toBe('Сезон 1, серия 2')
    expect(continueMeta(episode({ season: 0, episode: 3 }))).toBe('Спецвыпуск 3 · 48 мин')
  })

  it('a Family member’s card starts with their name', () => {
    expect(
      continueMeta(
        episode({
          viewer: { userId: 2, name: 'Вася', avatar: '', positionMs: 0 },
        }),
      ),
    ).toBe('Вася · С1, Э2 · 48 мин')
  })
})

describe('the card', () => {
  const show = (c: CardData, onChanged = () => {}) =>
    render(
      <MemoryRouter>
        <ContinueCard card={c} onChanged={onChanged} />
      </MemoryRouter>,
    )

  it('links to its page with its words, the bar while under way, nothing under the art', () => {
    show(episode({ progress: 0.4 }))
    const link = screen.getByRole('link', {
      name: 'Мастер и Маргарита · С1, Э2 · 29 мин',
    })
    expect(link).toHaveAttribute('href', '/item/7')
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '40')
  })

  it('the logo stands for the title when there is one', () => {
    show(episode({ logo: '/api/images/local/4/logo' }))
    expect(screen.getByRole('img', { name: 'Мастер и Маргарита' })).toHaveAttribute('src', '/api/images/local/4/logo')
  })

  // an addon's «Продолжить» card (id 0, key «addon:<id>:…», from /api/home?addons=1) is drawn as a library one:
  // the server's logo (in the viewer's language) stands for the title, else the title's words
  it('an addon card draws its logo as a library card does, else its title', () => {
    const addon = (over: Partial<CardData> = {}) =>
      card(0, {
        kind: 'movie',
        title: 'Shogun',
        onServer: false,
        progress: 0.25,
        durationSec: 3600,
        tmdbKind: 'movie',
        tmdbId: 5,
        addonId: 'seed',
        key: 'addon:seed:s-1',
        href: '/addons/seed/watch/movie/5',
        ...over,
      })
    const { unmount } = show(addon({ logo: '/api/images/tmdb/shogun/logo' }))
    expect(screen.getByRole('img', { name: 'Shogun' })).toHaveAttribute('src', '/api/images/tmdb/shogun/logo')
    unmount()
    show(addon({ logo: '' }))
    expect(screen.queryByRole('img', { name: 'Shogun' })).not.toBeInTheDocument()
    expect(screen.getByText('Shogun')).toBeInTheDocument()
  })

  it('the logo of a card past the first few waits until it is near the screen, as its art', () => {
    show(episode({ logo: '/api/images/local/4/logo' }))
    expect(screen.getByRole('img', { name: 'Мастер и Маргарита' })).toHaveAttribute('loading', 'lazy')
  })

  it('«•••»: resume, the episode, the show, the mark (which asks Home again)', async () => {
    const onChanged = vi.fn()
    show(episode(), onChanged)
    fireEvent.click(screen.getByRole('button', { name: 'Действия: Мастер и Маргарита' }))
    expect(await screen.findByRole('menuitem', { name: 'Продолжить' })).toBeInTheDocument()
    expect(screen.getByRole('menuitem', { name: 'Перейти к серии' })).toBeInTheDocument()
    expect(screen.getByRole('menuitem', { name: 'Перейти к сериалу' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('menuitem', { name: 'Отметить как просмотренное' }))
    await waitFor(() => expect(onChanged).toHaveBeenCalled())
    expect(setWatched).toHaveBeenCalledWith(7, true)
  })

  it('«Продолжить» of a member’s card plays from the member’s place, as its click does', async () => {
    function Where() {
      const loc = useLocation()
      return <p>at {loc.pathname + loc.search}</p>
    }
    render(
      <MemoryRouter initialEntries={['/']}>
        <Routes>
          <Route path="/" element={<ContinueCard card={episode({ viewer: { userId: 2, name: 'Вася', avatar: '', positionMs: 600_000 } })} onChanged={() => {}} />} />
          <Route path="/watch/:id" element={<Where />} />
        </Routes>
      </MemoryRouter>,
    )
    fireEvent.click(screen.getByRole('button', { name: /^Действия/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Продолжить' }))
    expect(await screen.findByText('at /watch/7?t=600')).toBeInTheDocument()
    expect(adoptProgress).toHaveBeenCalledWith(7, 2)
  })

  it('a film has «Подробнее» and no show; a title off the library has no mark', () => {
    show(
      card(0, {
        onServer: false,
        tmdbKind: 'movie',
        tmdbId: 5,
        durationSec: 600,
      }),
    )
    fireEvent.click(screen.getByRole('button', { name: /^Действия/ }))
    expect(screen.getByRole('menuitem', { name: 'Подробнее' })).toBeInTheDocument()
    expect(screen.queryByRole('menuitem', { name: 'Перейти к сериалу' })).toBeNull()
    expect(screen.queryByRole('menuitem', { name: 'Отметить как просмотренное' })).toBeNull()
  })
})
