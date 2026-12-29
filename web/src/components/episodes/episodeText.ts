// How an episode and a season are named in text («С1 Э4», «Сезон 2»). Apart
// from EpisodeList: most screens want the words, not the list with its styles.
import type { Episode, Season } from '../../api/types'
import { t as tr } from '../../i18n'

/** «С1 Э4», or «Спецвыпуск 2» for season 0. */
export const episodeCode = (e: Pick<Episode, 'seasonNo' | 'episodeNo'>) =>
  e.seasonNo === 0 ? tr('comp.episode.special', { n: e.episodeNo }) : tr('comp.episode.code', { season: e.seasonNo, episode: e.episodeNo })

export const seasonLabel = (s: Pick<Season, 'number'>) => (s.number === 0 ? tr('comp.episode.specials') : tr('comp.episode.season', { n: s.number }))

export function episodeTitle(e: Pick<Episode, 'title' | 'episodeNo'>): string {
  const name = e.title.trim()
  return name && !/^(серия|episode)\s*\d+$/i.test(name) ? name : tr('comp.episode.number', { n: e.episodeNo })
}

export function episodesCount(n: number): string {
  return tr('comp.episode.count', { count: n })
}
