// The disk as one bar: a coloured segment per category and the free space,
// like «Хранилище» in macOS settings, with a legend underneath. The same
// meter draws a size that is not a disk's (the library before and after
// compression): its own line at the head (`summary`), no free part (`noFree`)
// and a line under the legend (`note`). With
// `onPick`, a category's segment and its legend item open what it is made
// of (the legend items are the buttons; the segments follow the pointer).
import { formatSize } from '../state/format'
import { t as tr, useT, type Key } from '../i18n'
import { Spinner } from '../ui/Spinner'
import styles from './DiskMeter.module.css'

export interface DiskSegment {
  id: string
  label: string
  bytes: number
  color: string
}

export interface DiskMeterProps {
  total: number
  free: number
  segments: DiskSegment[]
  /** Short title above the bar. */
  title?: string
  /** A category was picked (its segment or legend item). */
  onPick?: (s: DiskSegment) => void
  /** The tooltip of a pickable category. */
  pickHint?: string
  /** The categories are still being counted (a pending report): the used
   * space they do not cover yet is one grey part, «Считаем…». */
  pending?: boolean
  /** The line at the head's trailing end in place of «Свободно N из M» (a bar that is not a disk: the library's size). */
  summary?: string
  /** The segments fill the bar: no «Свободно» in the legend. */
  noFree?: boolean
  /** The line under the legend. */
  note?: string
}

/** Names (catalog keys) and colours (palette tokens) of /api/files/usage categories for the meter. */
export const DISK_CATEGORIES: Record<string, { label: Key; color: string }> = {
  movies: { label: 'comp.disk.movies', color: 'var(--blue)' },
  series: { label: 'comp.disk.series', color: 'var(--purple)' },
  music: { label: 'comp.disk.music', color: 'var(--pink)' },
  books: { label: 'comp.disk.books', color: 'var(--orange)' },
  other: { label: 'comp.disk.other', color: 'var(--gray)' },
}

/** The colours the addons' categories take in turn (D4). */
export const ADDON_COLORS = ['var(--green)', 'var(--teal)', 'var(--indigo)', 'var(--yellow)']

/**
 * The meter's segments of a usage report's categories: the core's by their
 * names and colours, an addon's (addon:<id>:<segment>) by the server's
 * label in the request's language and the next colour of ADDON_COLORS.
 */
export function segmentsOf(categories: { id: string; bytes: number; label?: string }[]): DiskSegment[] {
  let addon = 0
  return categories
    .filter((c) => c.bytes > 0)
    .map((c) => {
      const cat = DISK_CATEGORIES[c.id]
      if (cat) return { id: c.id, bytes: c.bytes, label: c.label || tr(cat.label), color: cat.color }
      const color = ADDON_COLORS[addon++ % ADDON_COLORS.length]!
      return { id: c.id, bytes: c.bytes, label: c.label || c.id, color }
    })
}

/** The id of the grey «Считаем…» part (withCounting). */
export const COUNTING_ID = 'counting'

/**
 * `segments` and, while the report is pending, the used space they do not
 * cover yet as one grey part: the bar shows what is used at once, like
 * macOS's storage bar does while it calculates.
 */
export function withCounting(segments: DiskSegment[], used: number, pending: boolean | undefined): DiskSegment[] {
  if (!pending) return segments
  const rest = used - segments.reduce((n, s) => n + s.bytes, 0)
  if (rest <= 0) return segments
  return [...segments, { id: COUNTING_ID, label: tr('comp.disk.counting'), bytes: rest, color: 'var(--gray-3)' }]
}

export interface UsageBarProps {
  segments: DiskSegment[]
  total: number
  /** The bar's name for assistive tech. */
  label: string
  /** Sets the bar's size: `--usage-h`, `--usage-gap`, `--usage-radius`, `--usage-bg`, `--usage-seg-min`. */
  className?: string
  /** A segment was picked (with it a segment has a pointer and a tooltip). */
  onPick?: (s: DiskSegment) => void
}

/** The bar of the disk's use: a segment per category, as wide as its share of `total`. */
export function UsageBar({ segments, total, label, className, onPick }: UsageBarProps) {
  const pct = (n: number) => `${total > 0 ? Math.max(0, (n / total) * 100) : 0}%`
  return (
    <span className={[styles.bar, className].filter(Boolean).join(' ')} role="img" aria-label={label}>
      {segments.map((s) => (
        <span
          key={s.id}
          className={`${styles.seg} ${onPick ? styles.pickable : ''}`}
          style={{ width: pct(s.bytes), background: s.color }}
          title={onPick ? `${s.label} · ${formatSize(s.bytes)}` : undefined}
          onClick={onPick ? () => onPick(s) : undefined}
        />
      ))}
    </span>
  )
}

export function DiskMeter({ total, free, segments: known, title, onPick, pickHint, pending, summary, noFree, note }: DiskMeterProps) {
  const t = useT()
  title ??= t('comp.disk.title')
  const used = Math.max(0, total - free)
  const segments = withCounting(known, used, pending)
  // the grey «Считаем…» part opens nothing
  const pick = onPick && ((s: DiskSegment) => s.id !== COUNTING_ID && onPick(s))
  const level = total > 0 ? used / total : 0
  return (
    <section className={styles.meter} aria-label={title}>
      <div className={styles.head}>
        <h3 className={styles.title}>{title}</h3>
        {summary !== undefined ? (
          <span className={styles.summary}>{summary}</span>
        ) : (
          <span className={`${styles.summary} ${level >= 0.85 ? styles.warn : ''}`}>
            {level >= 0.95 ? t('comp.disk.almostFull') : level >= 0.85 ? t('comp.disk.runningOut') : ''}
            {t('comp.disk.freeOf', { free: formatSize(free), total: formatSize(total) })}
          </span>
        )}
      </div>
      <UsageBar segments={segments} total={total} label={t('comp.disk.usedOf', { used: formatSize(used), total: formatSize(total) })} onPick={pick} />
      <ul className={styles.legend}>
        {segments.map((s) => {
          const inner = (
            <>
              {s.id === COUNTING_ID ? <Spinner className={styles.counting} /> : <span className={styles.dot} style={{ background: s.color }} />}
              <span className={styles.name}>{s.label}</span>
              <span className={styles.size}>{formatSize(s.bytes)}</span>
            </>
          )
          return (
            <li key={s.id}>
              {onPick && s.id !== COUNTING_ID ? (
                <button type="button" className={styles.item} title={pickHint} onClick={() => onPick(s)}>
                  {inner}
                </button>
              ) : (
                <span className={styles.item}>{inner}</span>
              )}
            </li>
          )
        })}
        {!noFree && (
          <li>
            <span className={styles.item}>
              <span className={`${styles.dot} ${styles.free}`} />
              <span className={styles.name}>{t('comp.disk.free')}</span>
              <span className={styles.size}>{formatSize(free)}</span>
            </span>
          </li>
        )}
      </ul>
      {note && <p className={styles.note}>{note}</p>}
    </section>
  )
}
