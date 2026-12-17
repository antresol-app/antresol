// «Сжатие сэкономило 412 ГБ»: what compression gave back, as the card at the
// top of the compression pages. One bar per disk of the library, over
// the whole disk: what is used now, what compression saved (the space the data
// would also hold without it) and the rest. The saving is part of the free
// space, so the legend gives the disk's real free space and says how much of
// it compression gave back. A saving that is more than the disk has room for is
// cut and says so. Under the bars, what still comes when the kept originals go
// («до 12 декабря» when the purges fall on several days), and how many files
// were compressed. Before the first compression finishes the card is a short
// empty state, not zeros. Over those lines, as Screen Time draws a week, the
// last 30 days as thin bars: what the jobs that finished on each day saved,
// green for what is freed and a paler green for what the kept originals will
// free; the top line is the busiest day's figure, the first day and «Сегодня»
// stand under the ends. No bars when nothing finished in those days.
// Under the chart, «Медиатека»: the whole library's size before compression,
// now, and once the kept originals are gone (LibrarySizeMeter).
// SavingsView is the card for the numbers it is given; SavingsCard asks the
// server for them (GET /api/admin/optimize/savings) and reads them again while
// the page is open and whenever the page's `refreshKey` changes (its own
// actions finished: a revert, a purge), so the card moves with the list. While
// the numbers are on their way a placeholder holds the card's place.
import { useState } from 'react'
import { getOptimizeSavings, type OptimizeDaySaving, type OptimizeDiskSavings, type OptimizeSavings } from '../../api/optimize'
import { locale, useT } from '../../i18n'
import { usePolling } from '../../state/usePolling'
import { Card } from '../../ui/Card'
import { Notice } from '../../ui/Notice'
import { Skeleton } from '../../ui/Skeleton'
import { formatSize } from '../../state/format'
import { DiskMeter, UsageBar, type DiskSegment } from '../DiskMeter'
import { Icon } from '../Icon'
import { diskFigures, pendingLine } from './format'
import styles from './SavingsCard.module.css'

/** How often the numbers are read again while the page is open: a compression ends every few minutes at best. */
export const SAVINGS_POLL_MS = 30_000

/** The bar's colours, from the palette: the data colours of the disk meter, blue for what is used, green for what compression gave back. */
const USED = 'var(--blue)'
const SAVED = 'var(--green)'
/** What the kept originals will free: the green of the saving, paler (as the chart draws it). */
const PENDING = 'color-mix(in srgb, var(--green) 40%, transparent)'

type T = ReturnType<typeof useT>

function DiskBlock({ disk, several, t }: { disk: OptimizeDiskSavings; several: boolean; t: T }) {
  const f = diskFigures(disk)
  const segments: DiskSegment[] = [
    { id: 'used', label: t('optimize.savings.used', { size: formatSize(f.used) }), bytes: f.used, color: USED },
    { id: 'saved', label: t('optimize.savings.freeSaved', { size: formatSize(f.saved) }), bytes: f.saved, color: SAVED },
  ].filter((s) => s.bytes > 0)
  const bar =
    f.saved > 0
      ? t('optimize.savings.barSaved', { total: formatSize(disk.total), used: formatSize(f.used), free: formatSize(f.free), saved: formatSize(f.saved) })
      : t('optimize.savings.bar', { total: formatSize(disk.total), used: formatSize(f.used), free: formatSize(f.free) })
  const percent = (n: number) => t('optimize.savings.percent', { n })
  return (
    <div className={styles.disk} data-testid="optimize-savings-disk">
      <div className={styles.diskHead}>
        <h4 className={styles.diskTitle}>{t('optimize.savings.disk', { size: formatSize(disk.total) })}</h4>
        {several && <span className={styles.roots}>{disk.roots.join(', ')}</span>}
      </div>
      <UsageBar className={styles.bar} segments={segments} total={disk.total} label={bar} />
      <ul className={styles.legend}>
        <li className={styles.item}>
          <span className={styles.dot} style={{ background: USED }} />
          {t('optimize.savings.used', { size: formatSize(f.used) })}
        </li>
        <li className={styles.item}>
          <span className={`${styles.dot} ${styles.dotFree}`} />
          {t('optimize.savings.free', { size: formatSize(f.free) })}
          {/* the saving is part of the free space: the disk's own number first, then how much of it compression gave back */}
          {f.saved > 0 && (
            <>
              ,{' '}
              <span className={styles.dot} style={{ background: SAVED }} />
              {t('optimize.savings.freeSaved', { size: formatSize(f.saved) })}
            </>
          )}
        </li>
      </ul>
      {f.capped ? (
        <p className={styles.note}>{t('optimize.savings.capped')}</p>
      ) : (
        // a saving too small to move the percent has nothing to compare
        f.saved > 0 && f.without !== f.now && <p className={styles.note}>{t('optimize.savings.without', { without: percent(f.without), now: percent(f.now) })}</p>
      )}
    </div>
  )
}

/** A day of the server ("2026-12-17") as the local calendar day it names, not UTC midnight. */
function dayOf(day: string): Date {
  const [y = 1970, m = 1, d = 1] = day.split('-').map(Number)
  return new Date(y, m - 1, d)
}

const shortDay = (day: string) => dayOf(day).toLocaleDateString(locale(), { day: 'numeric', month: 'short' })

/** The last 30 days as bars: what was freed each day and, paler on top, what the kept originals will free. */
export function SavingsChart({ days }: { days: OptimizeDaySaving[] }) {
  const t = useT()
  const sums = days.map((d) => Math.max(0, d.saved) + Math.max(0, d.kept))
  const max = Math.max(0, ...sums)
  if (days.length === 0 || max <= 0) return null
  const busiest = days[sums.indexOf(max)]?.day ?? ''
  const first = days[0]?.day ?? ''
  const total = sums.reduce((a, b) => a + b, 0)
  const kept = days.some((d) => d.kept > 0)
  const pct = (n: number) => `${(Math.max(0, n) / max) * 100}%`
  return (
    <figure className={styles.chart} data-testid="optimize-savings-chart">
      <ol className={styles.plot} role="img" aria-label={t('optimize.savings.chart', { total: formatSize(total), max: formatSize(max), day: shortDay(busiest) })}>
        {days.map((d) => (
          <li key={d.day} className={styles.day} title={t('optimize.savings.chartDay', { day: shortDay(d.day), size: formatSize(Math.max(0, d.saved) + Math.max(0, d.kept)) })}>
            {d.kept > 0 && <span className={`${styles.barPart} ${styles.barKept}`} style={{ height: pct(d.kept) }} />}
            {d.saved > 0 && <span className={styles.barPart} style={{ height: pct(d.saved) }} />}
          </li>
        ))}
      </ol>
      <span className={styles.scale} aria-hidden>
        {formatSize(max)}
      </span>
      <figcaption className={styles.axis} aria-hidden>
        <span>{shortDay(first)}</span>
        <span>{t('optimize.savings.today')}</span>
      </figcaption>
      {kept && (
        <ul className={`${styles.legend} ${styles.chartLegend}`} aria-hidden>
          <li className={styles.item}>
            <span className={styles.dot} style={{ background: SAVED }} />
            {t('optimize.savings.legendSaved')}
          </li>
          <li className={styles.item}>
            <span className={`${styles.dot} ${styles.dotKept}`} />
            {t('optimize.savings.legendKept')}
          </li>
        </ul>
      )}
    </figure>
  )
}

/**
 * «Медиатека»: the library's size as compression changed it, as the storage meter of «Файлы» draws a disk — one bar as long as
 * the library was before compression: its files now (blue), what compression has already freed (green) and what the kept
 * originals will free when they go (paler green). The head says the two ends («было 2,4 ТБ → станет 2,0 ТБ»); while originals
 * are kept the line under it says what the library takes on the disk now, the originals with it. None from an older server, or
 * before anything was compressed.
 */
export function LibrarySizeMeter({ savings }: { savings: OptimizeSavings }) {
  const t = useT()
  const lib = savings.library
  if (!lib || lib.before <= 0) return null
  const pending = Math.max(0, Math.min(savings.pending, lib.before - lib.bytes))
  const freed = Math.max(0, lib.before - lib.bytes - pending)
  const segments: DiskSegment[] = [
    { id: 'library', label: t('optimize.library.files'), bytes: lib.bytes, color: USED },
    { id: 'freed', label: t('optimize.library.freed'), bytes: freed, color: SAVED },
    { id: 'pending', label: t('optimize.library.pending'), bytes: pending, color: PENDING },
  ].filter((x) => x.bytes > 0)
  return (
    <div className={styles.library} data-testid="optimize-library">
      <DiskMeter
        title={t('optimize.library.title')}
        total={lib.before}
        free={0}
        segments={segments}
        noFree
        summary={t(pending > 0 ? 'optimize.library.summary' : 'optimize.library.summaryDone', { before: formatSize(lib.before), after: formatSize(lib.bytes) })}
        note={lib.kept > 0 ? t('optimize.library.now', { now: formatSize(lib.bytes + lib.kept), kept: formatSize(lib.kept) }) : undefined}
      />
    </div>
  )
}

export function SavingsView({ savings }: { savings: OptimizeSavings }) {
  const t = useT()
  if (savings.files <= 0) {
    return (
      <Card as="section" className={styles.empty} aria-label={t('optimize.savings.empty')} data-testid="optimize-savings">
        <span className={styles.emptyIcon} aria-hidden>
          <Icon name="collapse" size={28} strokeWidth={1.6} />
        </span>
        <div className={styles.emptyText}>
          <h3 className={styles.emptyTitle}>{t('optimize.savings.empty')}</h3>
          <p className={styles.note}>{t('optimize.savings.emptyHint')}</p>
        </div>
      </Card>
    )
  }
  const title = savings.saved > 0 ? t('optimize.savings.title', { saved: formatSize(savings.saved) }) : t('optimize.savings.pendingOnly')
  const facts = [t('optimize.savings.files', { count: savings.files }), savings.savedLast30Days > 0 ? t('optimize.savings.month', { saved: formatSize(savings.savedLast30Days) }) : '']
  return (
    <Card as="section" className={styles.card} aria-labelledby="optimize-savings-title" data-testid="optimize-savings">
      <h3 id="optimize-savings-title" className={styles.headline}>
        {title}
      </h3>
      {savings.days && <SavingsChart days={savings.days} />}
      <LibrarySizeMeter savings={savings} />
      {savings.disks.length > 0 && (
        <div className={styles.disks}>
          {savings.disks.map((d, i) => (
            <DiskBlock key={`${i}:${d.roots.join('|')}`} disk={d} several={savings.disks.length > 1} t={t} />
          ))}
        </div>
      )}
      {savings.pending > 0 && savings.pendingDate && <p className={styles.pending}>{pendingLine(savings.pending, savings.pendingDate, savings.pendingLastDate, t)}</p>}
      <p className={styles.facts}>{facts.filter(Boolean).join(' · ')}</p>
    </Card>
  )
}

/** What stands where the card will be: as tall as a card of one disk (each block is a line of the type it stands for), so the page below does not jump. */
function SavingsPlaceholder() {
  return (
    <Card className={styles.card} aria-busy="true" data-testid="optimize-savings-loading">
      <Skeleton className={styles.skHeadline} />
      <div className={styles.disks}>
        <div className={styles.disk}>
          <Skeleton className={styles.skTitle} />
          <Skeleton className={styles.skBar} />
          <Skeleton className={styles.skLegend} />
          <Skeleton className={styles.skNote} />
        </div>
      </div>
      <Skeleton className={styles.skPending} />
      <Skeleton className={styles.skFacts} />
    </Card>
  )
}

/**
 * The card with its own numbers: asked at once, again while the page is open, and again when `refreshKey` changes. A failure shows
 * only when there is nothing older to show.
 */
export function SavingsCard({ refreshKey }: { refreshKey?: string | number }) {
  const t = useT()
  const [data, setData] = useState<OptimizeSavings | null>(null)
  const [failed, setFailed] = useState(false)
  usePolling(
    async (signal) => {
      try {
        const v = await getOptimizeSavings(signal)
        // an answer that is not the savings (a proxy's page) is no savings
        if (!Array.isArray(v?.disks)) throw new Error('not the savings')
        setData(v)
        setFailed(false)
      } catch {
        if (!signal.aborted) setFailed(true)
      }
    },
    SAVINGS_POLL_MS,
    { key: refreshKey },
  )
  if (data) return <SavingsView savings={data} />
  return failed ? <Notice tone="destructive">{t('optimize.savings.loadFailed')}</Notice> : <SavingsPlaceholder />
}
