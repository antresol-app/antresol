// How the episode guide groups a series' episodes into seasons. TMDB lists an
// anime as one long season while its releases count several: the server then
// sends the anime's own seasons (TitleEpisodes.animeSeasons) over the same
// episodes, and the guide offers both views, «Как в релизах» and «Как в TMDB».
// The rows are always the episodes as the server sent them; only their
// grouping and the number shown first change.
import type { AnimeSeason, TitleEpisode } from '../../api/types'

export type GuideView = 'released' | 'tmdb'

/** TMDB's order of seasons: the specials (season 0) last. */
export const seasonOrder = (a: number, b: number) => (a === 0 ? 1 : b === 0 ? -1 : a - b)

/** One row of the guide: the episode and its numbers in the view. */
export interface GuideRow {
  ep: TitleEpisode
  /** The number shown first: TMDB's in the TMDB view, the one in the anime's season in the released view. */
  no: number
  /** Released view: TMDB's own number, when it differs from `no`. */
  tmdbNo?: number
}

export interface GuideSeason {
  /** The segment's value, unique in a view. */
  id: string
  /** 'anime': a season of the anime; 'tmdb': a season of TMDB's (every season of the TMDB view). */
  kind: 'anime' | 'tmdb'
  number: number
  rows: GuideRow[]
}

/** The episodes by TMDB's seasons. */
export function tmdbSeasons(episodes: TitleEpisode[]): GuideSeason[] {
  return [...new Set(episodes.map((e) => e.season))]
    .sort(seasonOrder)
    .map((n) => ({ id: `t${n}`, kind: 'tmdb', number: n, rows: episodes.filter((e) => e.season === n).map((ep) => ({ ep, no: ep.number })) }))
}

/**
 * The episodes by the anime's seasons, each row numbered inside its season;
 * the episodes in none of them (specials, what the series' group lacks yet)
 * follow, under their TMDB seasons. A season of the anime with no episode in
 * the list is left out.
 */
export function releasedSeasons(episodes: TitleEpisode[], anime: AnimeSeason[]): GuideSeason[] {
  const byKey = new Map(episodes.map((e) => [`${e.season}:${e.number}`, e]))
  const used = new Set<TitleEpisode>()
  const out: GuideSeason[] = []
  for (const s of [...anime].sort((a, b) => a.season - b.season)) {
    const rows: GuideRow[] = []
    s.episodes.forEach(([season, number], i) => {
      const ep = byKey.get(`${season}:${number}`)
      if (!ep || used.has(ep)) return
      used.add(ep)
      rows.push({ ep, no: i + 1, tmdbNo: ep.number === i + 1 ? undefined : ep.number })
    })
    if (rows.length > 0) out.push({ id: `a${s.season}`, kind: 'anime', number: s.season, rows })
  }
  const rest = tmdbSeasons(episodes.filter((e) => !used.has(e)))
  return out.concat(rest)
}

/** The released view exists: some episode of the list lies in a season of the anime. */
export const hasReleasedView = (seasons: GuideSeason[]) => seasons.some((s) => s.kind === 'anime')
