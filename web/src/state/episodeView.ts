// How the episode guide of an anime series groups its seasons, remembered per
// title on this device: «Как в релизах» (the default) or «Как в TMDB».
// Plain localStorage (any failure just means "not remembered").
import type { GuideView } from '../components/episodes/animeSeasons'

const key = (kind: string, tmdbId: number) => `antresol.episodeView.${kind}.${tmdbId}`

export function readEpisodeView(kind: string, tmdbId: number): GuideView {
  try {
    return localStorage.getItem(key(kind, tmdbId)) === 'tmdb' ? 'tmdb' : 'released'
  } catch {
    return 'released'
  }
}

export function writeEpisodeView(kind: string, tmdbId: number, view: GuideView): void {
  try {
    localStorage.setItem(key(kind, tmdbId), view)
  } catch {
    /* private mode or blocked storage: the choice just isn't remembered */
  }
}
