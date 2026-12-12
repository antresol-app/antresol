// How a library file reads in the optimizer's lists: its name (a movie's
// title, or «Сериал · С2 Э6 · Серия»), what it is («H.264 · 1080p · 11,3
// Мбит/с») and what it would become, and why a file is left out.
import type { OptimizeSkippedFile, OptimizeSuggestion } from '../../api/optimize'
import type { Key, TFunction } from '../../i18n'
import { episodeCode } from '../EpisodeList'
import { bitrateText, codecName, reasonText } from './format'

/** A file's name: a movie's title, or «Сериал · С2 Э6 · Серия». */
export function fileTitle(s: { title: string; show: string; season: number; episode: number }): string {
  if (!s.show) return s.title
  const code = s.episode > 0 ? episodeCode({ seasonNo: s.season, episodeNo: s.episode }) : ''
  return [s.show, code, s.title].filter(Boolean).join(' · ')
}

const height = (h: number) => (h > 0 ? `${h}p` : '')

/** What a file is: «H.264 · 1080p · 11,3 Мбит/с»; music has no picture; '' when nothing is known. */
export function fileFacts(s: { kind: string; codec: string; height: number; bitrate: number }, t: TFunction): string {
  const picture = s.kind === 'audio' ? '' : height(s.height)
  return [codecName(s.codec), picture, bitrateText(s.bitrate, t)].filter(Boolean).join(' · ')
}

/** What a suggested file is and what it would become: «H.264 · 1080p · 11,3 Мбит/с → HEVC · Сбалансированное · 6,1 Мбит/с» (and «· и тяжёлый звук» when its audio is slimmed too), or «Тяжёлый звук · …» when only the audio changes. */
export function suggestionLine(s: OptimizeSuggestion, t: TFunction): string {
  const from = fileFacts(s, t)
  if (s.kind === 'audio') return t('optimize.suggest.change', { from, to: `MP3 · ${t(`optimize.mp3.${s.quality}` as Key)}` })
  // the picture is copied, only the heavy audio changes
  if (s.audioOnly) return t('optimize.suggest.heavyAudio', { facts: from })
  const to = ['HEVC', s.outHeight !== s.height ? height(s.outHeight) : '', t(`optimize.quality.${s.quality}` as Key), bitrateText(s.outBitrate, t)].filter(Boolean).join(' · ')
  const line = t('optimize.suggest.change', { from, to })
  return s.audioSaving ? t('optimize.suggest.withAudio', { line }) : line
}

/** Why a file is left out, in words: its code's, or for a file tried before how that ended («Раньше уже пробовали: отменено»). */
export function skippedWhy(f: OptimizeSkippedFile, t: TFunction): string {
  if (f.reason === 'tried' && f.detail) {
    const why = reasonText(f.detail, t)
    // a sentence goes on after the colon in lower case, an acronym («HDR») keeps its capitals
    return t('optimize.skipped.tried', { why: /^\p{Lu}\p{Ll}/u.test(why) ? why.charAt(0).toLowerCase() + why.slice(1) : why })
  }
  return reasonText(f.reason, t)
}
