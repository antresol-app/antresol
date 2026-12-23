// The card at the top of «Сжатие», as «Хранилище» of an iPhone: what
// compression has saved, the library before and now («1,3 ТБ → 803 ГБ»), and
// one bar of the library as it is now, each part a state its files are in
// (compressed, already compact, held by downloads…). The page's rows under the
// card have the same colours and are the bar's legend. The days and the disks
// are the history's (SavingsCard).
import type { OptimizeSavings } from '../../api/optimize'
import { useT } from '../../i18n'
import { formatSize } from '../../state/format'
import { Card } from '../../ui/Card'
import { Notice } from '../../ui/Notice'
import { UsageBar, type DiskSegment } from '../DiskMeter'
import { pendingLine } from './format'
import { SavingsPlaceholder } from './SavingsCard'
import styles from './SavingsCard.module.css'

export function LibraryCard({ savings, failed, parts }: { savings: OptimizeSavings | null; failed: boolean; parts: DiskSegment[] }) {
  const t = useT()
  if (!savings) return failed ? <Notice tone="destructive">{t('optimize.savings.loadFailed')}</Notice> : <SavingsPlaceholder />
  const title = savings.files <= 0 ? t('optimize.savings.empty') : savings.saved > 0 ? t('optimize.savings.title', { saved: formatSize(savings.saved) }) : t('optimize.savings.pendingOnly')
  const lib = savings.library
  const segments = parts.filter((p) => p.bytes > 0)
  return (
    <Card as="section" className={styles.card} aria-labelledby="optimize-library-title" data-testid="optimize-library-card">
      <div className={styles.libraryHead}>
        <h3 id="optimize-library-title" className={styles.headline}>
          {title}
        </h3>
        {lib && lib.before > lib.bytes && <span className={styles.libraryChange}>{t('optimize.library.change', { before: formatSize(lib.before), after: formatSize(lib.bytes) })}</span>}
      </div>
      {segments.length > 0 && (
        <UsageBar
          className={styles.bar}
          segments={segments}
          total={segments.reduce((n, p) => n + p.bytes, 0)}
          label={`${t('optimize.library.title')}: ${segments.map((p) => `${p.label} ${formatSize(p.bytes)}`).join(', ')}`}
        />
      )}
      {savings.pending > 0 && savings.pendingDate && <p className={styles.pending}>{pendingLine(savings.pending, savings.pendingDate, savings.pendingLastDate, t)}</p>}
    </Card>
  )
}
