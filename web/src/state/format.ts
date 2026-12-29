// Number words and byte/speed formatting, one for the whole app.
import { locale, t, type Key } from '../i18n'

const nums = new Map<string, Intl.NumberFormat>()
const num = (n: number) => {
  let f = nums.get(locale())
  if (!f) nums.set(locale(), (f = new Intl.NumberFormat(locale(), { maximumFractionDigits: 2 })))
  return f.format(n)
}

const UNITS: [number, Key][] = [
  [1e12, 'common.unit.TB'],
  [1e9, 'common.unit.GB'],
  [1e6, 'common.unit.MB'],
]

/**
 * A size in decimal units, as Finder and iOS count them: «512 байт», «4 КБ»,
 * «1,23 ГБ». The only size formatter: a disk reads the same on every screen.
 */
export function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return `0 ${t('common.unit.B')}`
  if (bytes < 1000) return t('files.size.bytes', { count: bytes })
  const unit = UNITS.find(([u]) => bytes >= u * 0.9995)
  if (!unit) return `${Math.round(bytes / 1e3)} ${t('common.unit.KB')}`
  return `${num(Number((bytes / unit[0]).toPrecision(3)))} ${t(unit[1])}`
}

/** Bytes per second as «2,4 МБ/с» / "2.4 MB/s". */
export function formatRate(bps: number): string {
  return t('common.perSecond', { size: formatSize(Math.max(0, bps)) })
}

/** «5 мин назад», «вчера», «12 марта». */
export function ago(iso: string | undefined | null, now = Date.now()): string {
  if (!iso) return ''
  const at = Date.parse(iso)
  if (Number.isNaN(at)) return ''
  const s = Math.max(0, (now - at) / 1000)
  if (s < 60) return t('common.ago.now')
  if (s < 3600) return t('common.ago.minutes', { n: Math.floor(s / 60) })
  if (s < 86400) return t('common.ago.hours', { n: Math.floor(s / 3600) })
  if (s < 2 * 86400) return t('common.ago.yesterday')
  return new Date(at).toLocaleDateString(locale(), { day: 'numeric', month: 'long', year: new Date(at).getFullYear() === new Date(now).getFullYear() ? undefined : 'numeric' })
}
