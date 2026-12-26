// How the optimizer's numbers and codes read. The totals as one line: «Освобождено 12 ГБ · ещё 3 ГБ освободится 5 декабря».
// Only the saving counts, never an original's whole size: while the original is kept the disk holds both files.
import { ApiError, errorText } from '../../api/client'
import { OPTIMIZE_CONFLICTS, type OptimizeDiskSavings, type OptimizeJobQuality, type OptimizePhase } from '../../api/optimize'
import { locale, type Key, type TFunction } from '../../i18n'
import { formatDuration } from '../../pages/files/model'
import { formatSize } from '../../state/format'

const PHASE_LABEL = {
  scan: 'optimize.phase.scan',
  probe: 'optimize.phase.probe',
  encode: 'optimize.phase.encode',
  verify: 'optimize.phase.verify',
} as const satisfies Record<OptimizePhase, Key>

/** The name of a running job's stage: «Подбор качества»; '' for none, or one this app does not know (an older app, a newer server). */
export function phaseName(phase: string | undefined, t: TFunction): string {
  return phase && Object.hasOwn(PHASE_LABEL, phase) ? t(PHASE_LABEL[phase as OptimizePhase]) : ''
}

/** A day as people say it: «8 декабря». */
export const dayText = (iso: string): string => new Date(iso).toLocaleDateString(locale(), { day: 'numeric', month: 'long' })

/** What a disk's bar draws, in bytes and whole percents. */
export interface DiskFigures {
  used: number
  /** what the disk has free: the saving and the rest */
  free: number
  /** the saving as the bar draws it: cut to the room the disk has; it is part of the free space (the space compression gave back) */
  saved: number
  /** what is free apart from the saving: the bar's last part */
  rest: number
  /** the saving was more than the disk has room for: without compression the data would not have fitted */
  capped: boolean
  /** how full the disk is, and how full it would be without compression (percent; `without` may be over 100) */
  now: number
  without: number
}

/** The bar of a disk: used, then what compression saved (cut to what fits), then the rest; the saving and the rest are the disk's free space. */
export function diskFigures(d: OptimizeDiskSavings): DiskFigures {
  const total = Math.max(d.total, 0)
  const used = Math.min(Math.max(d.used, 0), total)
  const room = total - used
  const want = Math.max(d.saved, 0)
  const saved = Math.min(want, room)
  const pct = (n: number) => (total > 0 ? Math.round((n * 100) / total) : 0)
  return { used, free: room, saved, rest: room - saved, capped: want > room, now: pct(used), without: pct(used + want) }
}

/**
 * When the kept originals go, as the card says it: «освободится 8 декабря» when it is one day, «освободится до 12 декабря» when the
 * purges fall on several (the last one's day), «освободится скоро» when that day is already past (the purge has not come round yet).
 */
export function pendingLine(pending: number, first: string, last: string | null | undefined, t: TFunction, now = Date.now()): string {
  const size = formatSize(pending)
  const end = last || first
  if (new Date(end).getTime() <= now) return t('optimize.savings.pendingSoon', { pending: size })
  const from = dayText(first)
  const to = dayText(end)
  return to === from ? t('optimize.savings.pending', { pending: size, date: from }) : t('optimize.savings.pendingUntil', { pending: size, date: to })
}

/** A skip or failure code in words; a code this app does not know yet is shown as it is. */
export function reasonText(code: string, t: TFunction): string {
  const words = t(`optimize.skip.${code}` as Key)
  return words === `optimize.skip.${code}` ? code : words
}

const likenessFormats = new Map<string, Intl.NumberFormat>()

/**
 * A likeness (SSIM, 0–1) as a percent with one decimal, in the language's typography («99,1 %» with a no-break space in
 * Russian, “99.1%” in English), cut down to the decimal, not rounded: a figure just under a quality floor must not read as
 * the floor («98,4 %» for 0.98496, never «98,5 %»).
 */
function likenessPercent(ssim: number): string {
  const key = locale()
  let f = likenessFormats.get(key)
  if (!f) likenessFormats.set(key, (f = new Intl.NumberFormat(key, { style: 'percent', minimumFractionDigits: 1, maximumFractionDigits: 1 })))
  // the small addend keeps 0.985, which the double holds as 0.98499…, at «98,5»
  return f.format(Math.floor(ssim * 1000 + 1e-9) / 1000)
}

/**
 * How well a job's picture was kept: `mean`, the likeness of the checked scenes («99,1 %»), and `worst`, the worst scene and
 * where it starts («98,6 % на 29:10», m:ss, h:mm:ss from an hour in). SSIM as a percent with one decimal, cut down (see
 * likenessPercent). null when the job was not measured (an old one, music, audio only) or its report holds no figures.
 */
export function qualityFacts(q: OptimizeJobQuality | null | undefined, t: TFunction): { mean: string; worst: string } | null {
  if (!q || !(q.ssim > 0) || !(q.worstSsim > 0)) return null
  return {
    mean: likenessPercent(q.ssim),
    worst: t('optimize.history.worstAt', { value: likenessPercent(q.worstSsim), at: formatDuration(Math.max(q.worstAtMs, 0) / 1000) }),
  }
}

/** What went wrong with an action on a job: the server's code in words, else its text. */
export function actionError(e: unknown, t: TFunction): string {
  if (e instanceof ApiError && (OPTIMIZE_CONFLICTS as readonly string[]).includes(e.message)) return t(`optimize.error.${e.message}` as Key)
  return errorText(e, t('optimize.history.actionFailed'))
}

const CODEC_NAMES: Record<string, string> = {
  h264: 'H.264',
  hevc: 'HEVC',
  av1: 'AV1',
  vp9: 'VP9',
  vp8: 'VP8',
  mpeg2video: 'MPEG-2',
  mpeg4: 'MPEG-4',
  msmpeg4v3: 'MPEG-4',
  vc1: 'VC-1',
  wmv3: 'WMV',
  flac: 'FLAC',
  alac: 'ALAC',
  wavpack: 'WavPack',
  ape: 'APE',
}

/** A codec as people write it: «H.264»; one this app does not know is shown in capitals. */
export function codecName(codec: string): string {
  if (!codec) return ''
  if (CODEC_NAMES[codec]) return CODEC_NAMES[codec]
  return codec.startsWith('pcm_') ? 'PCM' : codec.toUpperCase()
}

/** A bit rate: «11,3 Мбит/с», «900 кбит/с»; '' when unknown. */
export function bitrateText(bps: number, t: TFunction): string {
  if (!(bps > 0)) return ''
  if (bps >= 1e6) return t('optimize.suggest.mbps', { n: (bps / 1e6).toLocaleString(locale(), { maximumFractionDigits: 1 }) })
  return t('optimize.suggest.kbps', { n: Math.round(bps / 1e3).toLocaleString(locale()) })
}

/**
 * What the library is made of for the compression: the codes of the server's skip reasons in a few groups, each with its colour
 * of the bar at the top of the page and what it means (optimize.suggest.group.<id>.hint, where the name does not say it). First
 * what is done, then what waits, then what stays as it is.
 */
export const SKIP_GROUPS = [
  { id: 'compressed', codes: ['compressed'], color: 'var(--green)' },
  { id: 'efficient', codes: ['conforms', 'not_lossless'], color: 'var(--blue)' },
  { id: 'queued', codes: ['queued'], color: 'var(--teal)' },
  { id: 'held', codes: ['addon', 'held', 'hardlink'], color: 'var(--orange)' },
  { id: 'tried', codes: ['tried', 'not_worth'], color: 'var(--gray)' },
  { id: 'unsupported', codes: ['dolby_vision', 'interlaced'], color: 'var(--purple)' },
  { id: 'unprobed', codes: ['no_probe'], color: 'var(--yellow)' },
] as const
const OTHER_COLOR = 'var(--gray-3)'

export type SkipGroupId = (typeof SKIP_GROUPS)[number]['id'] | 'other'

export interface SkipGroup {
  id: SkipGroupId
  count: number
  /** the size of its files, 0 when the server does not say */
  bytes: number
  color: string
  /** the codes of the group that have files, with their counts */
  codes: [string, number][]
}

/** The skipped counts in groups, in the order of SKIP_GROUPS; every other code (also one this app does not know yet) goes to «other», last. Empty groups are left out. */
export function skipGroups(skipped: Record<string, number>, bytes: Record<string, number> = {}): SkipGroup[] {
  const known = new Set<string>(SKIP_GROUPS.flatMap((g) => g.codes))
  const group = (id: SkipGroupId, color: string, all: readonly string[]): SkipGroup => {
    const codes = all.filter((c) => (skipped[c] ?? 0) > 0).map((c): [string, number] => [c, skipped[c] ?? 0])
    return { id, color, codes, count: codes.reduce((n, [, c]) => n + c, 0), bytes: codes.reduce((n, [c]) => n + (bytes[c] ?? 0), 0) }
  }
  const groups = SKIP_GROUPS.map((g) => group(g.id, g.color, g.codes))
  groups.push(group('other', OTHER_COLOR, Object.keys(skipped).filter((c) => !known.has(c)).sort()))
  return groups.filter((g) => g.count > 0)
}

/** When the library is compressed next: «Ночью в 01:00», «В 14:00», «Пн, 01:00». */
export function nextRunText(next: { at: string; day?: number }, t: TFunction): string {
  if (next.day !== undefined) return t('tasks.queue.windowDay', { day: t(`tasks.day.${next.day}` as Key), at: next.at })
  const hour = Number(next.at.slice(0, 2))
  return t(hour >= 20 || hour < 6 ? 'optimize.next.tonight' : 'tasks.queue.window', { at: next.at })
}

/** A file's sizes as a list row says them, the unit once when both share it: «10,5 → ≈1,9 ГБ», «900 МБ → ≈1,2 ГБ»; the size alone while no estimate is known. */
export function sizesShort(before: number, after: number, t: TFunction): string {
  const from = formatSize(before)
  if (after <= 0) return from
  const to = formatSize(after)
  const unit = (s: string) => s.slice(s.lastIndexOf(' ') + 1)
  const head = unit(from) === unit(to) ? from.slice(0, from.lastIndexOf(' ')) : from
  return t('optimize.history.sizesEst', { before: head, after: to })
}
