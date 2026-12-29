// What the invitation sheet names under its title: the episode «С1, Э5 · Хорошая жизнь · Миллиарды», or the movie's
// title. The episode's code and name come first (what the player shows under the series title), the series last.
import type { Episode } from '../api/types'
import { episodeCode, episodeTitle } from '../components/episodes/episodeText'

/**
 * The line for the title a session is on. `ep` is the episode when it is known (the page's «Смотреть» of a series,
 * the player's own episode); `seriesTitle` the series' name when the caller has it (an episode's page does not: its
 * card carries «Сериал · Сезон 1, серия 5» in the subtitle).
 */
export function togetherLine(item: { kind: string; title: string; subtitle: string }, ep?: Episode, seriesTitle?: string): string {
  const [fromSubtitle = '', ...rest] = item.subtitle.split(' · ')
  const series = seriesTitle || (item.kind === 'series' ? item.title : fromSubtitle) || ''
  if (ep) return [episodeCode(ep), episodeTitle(ep), series].filter(Boolean).join(' · ')
  if (item.kind === 'episode') return [rest.join(' · '), item.title, series].filter(Boolean).join(' · ')
  return item.title
}
