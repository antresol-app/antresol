// The files of one group of «Не предлагается», in a sheet: each as a card like
// the suggestions' — its name, what it is (codec, picture, bit rate), its size —
// and the reason it is left out in words (the server says it per file: the same
// judgement the counts come from). The biggest first, the server's cap says
// how many it sends; «Показать ещё» shows them a hundred at a time.
import { useEffect, useState } from 'react'
import { errorText } from '../../api/client'
import { getOptimizeSkipped, type OptimizeSkippedList } from '../../api/optimize'
import { fileFacts, fileTitle, skippedWhy } from '../../components/optimize/fileText'
import type { SkipGroup } from '../../components/optimize/format'
import { useT, type Key } from '../../i18n'
import { formatSize } from '../../state/format'
import { Button } from '../../ui/Button'
import { GroupedSection, ListRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Sheet } from '../../ui/Sheet'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'
import styles from './OptimizeSuggestions.module.css'

/** How many rows show before «Показать ещё». */
export const SKIPPED_PAGE = 100

export function OptimizeSkipped({ group, onClose }: { group: SkipGroup; onClose: () => void }) {
  const t = useT()
  const [list, setList] = useState<OptimizeSkippedList | null>(null)
  const [error, setError] = useState('')
  const [shown, setShown] = useState(SKIPPED_PAGE)
  const [attempt, setAttempt] = useState(0)
  const codes = group.codes.map(([code]) => code).join(',')

  useEffect(() => {
    const ac = new AbortController()
    setError('')
    getOptimizeSkipped(codes.split(','), undefined, ac.signal).then(setList, (e: unknown) => !ac.signal.aborted && setError(errorText(e, t('optimize.skipped.loadFailed'))))
    return () => ac.abort()
  }, [codes, attempt, t])

  const files = list?.files ?? []
  return (
    <Sheet
      title={t(`optimize.suggest.group.${group.id}` as Key)}
      message={list ? t('optimize.skipped.summary', { count: list.total, size: formatSize(list.bytes) }) : undefined}
      role="dialog"
      size="large"
      dismissOnOutside
      onCancel={onClose}
    >
      {error && (
        <Notice tone="destructive" className={styles.notice} actions={<Button size="small" variant="secondary" onClick={() => setAttempt((n) => n + 1)}>{t('optimize.history.retry')}</Button>}>
          {error}
        </Notice>
      )}
      {!list && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('optimize.skipped.loading')}
        </div>
      )}
      {list && files.length === 0 && <p className={m.groupFoot}>{t('optimize.skipped.empty')}</p>}
      {files.length > 0 && (
        <GroupedSection footer={list && list.total > Math.min(shown, files.length) ? t('optimize.skipped.shown', { shown: Math.min(shown, files.length), total: list.total }) : undefined}>
          {files.slice(0, shown).map((f) => (
            <ListRow
              key={f.fileId}
              label={fileTitle(f)}
              hint={
                <>
                  <span className={styles.why}>{skippedWhy(f, t)}</span>
                  {fileFacts(f, t)}
                </>
              }
            >
              {f.size > 0 && <span className={styles.after}>{formatSize(f.size)}</span>}
            </ListRow>
          ))}
        </GroupedSection>
      )}
      {files.length > shown && (
        <div className={styles.more}>
          <Button size="small" variant="secondary" onClick={() => setShown((n) => n + SKIPPED_PAGE)}>
            {t('optimize.history.more')}
          </Button>
        </div>
      )}
    </Sheet>
  )
}
