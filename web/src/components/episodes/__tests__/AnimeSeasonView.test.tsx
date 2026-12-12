import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { AnimeSeason, TitleEpisodes } from '../../../api/types'
import { resetAddonsForTests } from '../../../addons/registry'
import { session } from '../../../state/session'
import { EpisodeGuide } from '../EpisodeGuide'
import { releasedSeasons } from '../animeSeasons'
import { ep, guide, lib } from './fixtures'

const json = (b: unknown) => new Response(JSON.stringify(b), { status: 200, headers: { 'Content-Type': 'application/json' } })

function serve(data: TitleEpisodes) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.endsWith('/episodes')) return json(data)
      if (url.endsWith('/choice')) return json({ choice: null })
      return json({ id: 2, name: 'Test', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: false, maxRating: null })
    }),
  )
}

const mount = (tmdbId = 5) =>
  render(
    <MemoryRouter>
      <EpisodeGuide kind="series" tmdbId={tmdbId} title="Show" />
    </MemoryRouter>,
  )

// TMDB lists one season of five episodes and a special; the anime counts two seasons
const named = (n: number, season = 1) => ep(n, { season, name: `E${season}.${n}`, sources: [lib()] })
const episodes = [named(1), named(2), named(3), named(4), named(5), named(1, 0)]
const anime: AnimeSeason[] = [
  { season: 1, name: 'Season 1', episodes: [[1, 1], [1, 2]] },
  { season: 2, name: 'Season 2', episodes: [[1, 3], [1, 4], [1, 5]] },
]
const withAnime = (): TitleEpisodes => ({ ...guide(episodes), animeSeasons: anime })

const radios = (group: string) => within(screen.getByRole('radiogroup', { name: group })).getAllByRole('radio')
const names = (group: string) => radios(group).map((r) => r.textContent)
const rowTexts = () => screen.getAllByRole('listitem').map((r) => r.textContent ?? '')

describe('EpisodeGuide: an anime in its own seasons', () => {
  beforeEach(async () => {
    session.reset()
    resetAddonsForTests()
    localStorage.clear()
    vi.stubGlobal('fetch', vi.fn(async () => json({ id: 2, name: 'Test', avatar: 'grad-1', hasPassword: false, isAdmin: false, isKid: false, maxRating: null })))
    await session.login(2)
  })
  afterEach(() => vi.unstubAllGlobals())

  it('with no map there is no «Вид» and the seasons are TMDB\'s', async () => {
    serve(guide(episodes))
    mount()
    await screen.findAllByRole('listitem')
    expect(screen.queryByRole('radiogroup', { name: 'Вид' })).toBeNull()
    expect(names('Сезон')).toEqual(['Сезон 1', 'Спецвыпуски'])
    expect(rowTexts()).toHaveLength(5)
  })

  it('a map that holds none of the episodes adds no «Вид» either', async () => {
    serve({ ...guide(episodes), animeSeasons: [{ season: 1, episodes: [[7, 1]] }] })
    mount()
    await screen.findAllByRole('listitem')
    expect(screen.queryByRole('radiogroup', { name: 'Вид' })).toBeNull()
  })

  it('opens «Как в релизах»: the anime\'s seasons, each episode numbered inside its season with TMDB\'s beside', async () => {
    serve(withAnime())
    mount()
    await screen.findAllByRole('listitem')
    expect(names('Вид')).toEqual(['Как в релизах', 'Как в TMDB'])
    expect(screen.getByRole('radio', { name: 'Как в релизах' })).toBeChecked()
    // the specials, which no anime season holds, stay under TMDB's season 0, last
    expect(names('Сезон')).toEqual(['Сезон 1', 'Сезон 2', 'Спецвыпуски'])
    // the first season: episodes 1 and 2, which TMDB numbers the same
    let rows = rowTexts()
    expect(rows).toHaveLength(2)
    expect(rows[0]).toContain('E1.1')
    expect(rows[1]).not.toContain('·')

    await userEvent.click(screen.getByRole('radio', { name: 'Сезон 2' }))
    rows = rowTexts()
    expect(rows).toHaveLength(3)
    // «1 · 3»: the first of the season, the third of TMDB's season
    expect(within(screen.getAllByRole('listitem')[0]!).getByText('· 3')).toBeInTheDocument()
    expect(rows[0]).toContain('E1.3')
    expect(rows[2]).toContain('3')
    expect(within(screen.getAllByRole('listitem')[2]!).getByText('· 5')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('radio', { name: 'Спецвыпуски' }))
    rows = rowTexts()
    expect(rows).toHaveLength(1)
    expect(rows[0]).toContain('E0.1')
    expect(rows[0]).not.toContain('·')
  })

  it('«Как в TMDB» is the guide as before, and the choice is kept per title', async () => {
    serve(withAnime())
    const first = mount()
    await screen.findAllByRole('listitem')
    await userEvent.click(screen.getByRole('radio', { name: 'Сезон 2' }))
    await userEvent.click(screen.getByRole('radio', { name: 'Как в TMDB' }))
    expect(screen.getByRole('radio', { name: 'Как в TMDB' })).toBeChecked()
    expect(names('Сезон')).toEqual(['Сезон 1', 'Спецвыпуски'])
    // the place stays on the same episode: its season in TMDB's grouping
    expect(screen.getByRole('radio', { name: 'Сезон 1' })).toBeChecked()
    const rows = rowTexts()
    expect(rows).toHaveLength(5)
    expect(rows.every((r) => !r.includes('·'))).toBe(true)
    expect(localStorage.getItem('antresol.episodeView.series.5')).toBe('tmdb')
    first.unmount()

    // opened again: still TMDB's, but another title has its own
    serve(withAnime())
    const second = mount()
    await screen.findAllByRole('listitem')
    expect(screen.getByRole('radio', { name: 'Как в TMDB' })).toBeChecked()
    second.unmount()
    serve(withAnime())
    mount(6)
    await screen.findAllByRole('listitem')
    expect(screen.getByRole('radio', { name: 'Как в релизах' })).toBeChecked()
  })

  it('opens on the anime season with the first unwatched episode', async () => {
    serve({ ...withAnime(), episodes: episodes.map((e) => (e.season === 1 && e.number <= 2 ? { ...e, watched: true } : e)) })
    mount()
    await screen.findAllByRole('listitem')
    expect(screen.getByRole('radio', { name: 'Сезон 2' })).toBeChecked()
  })

  it('the source sheet names the episode by its number in the season', async () => {
    serve(withAnime())
    mount()
    await screen.findAllByRole('listitem')
    await userEvent.click(screen.getByRole('radio', { name: 'Сезон 2' }))
    await userEvent.click(within(screen.getAllByRole('listitem')[1]!).getByRole('button', { name: 'Выбрать источник' }))
    // the second of the season is TMDB's fourth
    expect(await within(await screen.findByRole('dialog')).findByText('Серия 2 · E1.4')).toBeInTheDocument()
  })
})

describe('releasedSeasons', () => {
  it('skips what the list lacks, numbers by place in the season and leaves the rest under TMDB\'s seasons', () => {
    const list = [named(1), named(3), named(4), named(2, 2)]
    const out = releasedSeasons(list, [
      { season: 3, episodes: [[1, 3], [1, 99], [1, 4]] },
      { season: 1, episodes: [[1, 1]] },
    ])
    expect(out.map((s) => [s.id, s.kind, s.number])).toEqual([['a1', 'anime', 1], ['a3', 'anime', 3], ['t2', 'tmdb', 2]])
    // the missing episode keeps its place: the next one is the third of the season
    expect(out[1]!.rows.map((r) => [r.ep.number, r.no, r.tmdbNo])).toEqual([[3, 1, 3], [4, 3, 4]])
    expect(out[0]!.rows[0]).toMatchObject({ no: 1, tmdbNo: undefined })
    // the rows are the very episodes of the list
    expect(out[0]!.rows[0]!.ep).toBe(list[0])
  })

  it('puts an episode in the first season that names it', () => {
    const list = [named(1)]
    const out = releasedSeasons(list, [{ season: 1, episodes: [[1, 1]] }, { season: 2, episodes: [[1, 1]] }])
    expect(out.map((s) => s.id)).toEqual(['a1'])
  })
})
