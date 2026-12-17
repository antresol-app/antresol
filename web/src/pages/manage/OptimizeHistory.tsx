// «Обработка медиатеки → Сжатие → История сжатия»: the jobs that are over,
// the one that ended last first — each with its state's ring (green check:
// compressed; red «!»: failed; grey: skipped, cancelled, the original
// restored), the title, what the file was and became (or is estimated to),
// the state and the reason it was left alone or failed, and when. A segmented
// control over the list picks what is shown: all of them, the compressed, the
// skipped, the failed (each with its count). A short list at first
// (HISTORY_SHORT rows), the rest behind «Показать все». A finished job whose
// original is still kept has «Вернуть оригинал»; a failed, skipped or
// cancelled one «Повторить»; the failed ones together «Повторить все». At the
// top «Удалить сохранённые оригиналы сейчас» (it gives up every undo at once,
// so it asks). The jobs still queued or running are the compression page's
// queue, not the history. Read again while the page is open.
// Its own endpoints (/api/admin/optimize/*), not the settings object.
import { useCallback, useEffect, useState } from 'react'
import { APP_NAME } from '../../brand'
import { errorText } from '../../api/client'
import {
  deleteOptimizeOriginals,
  listOptimizeJobs,
  retryOptimizeJob,
  revertOptimizeJob,
  type OptimizeJob,
  type OptimizeJobs,
} from '../../api/optimize'
import { Icon } from '../../components/Icon'
import { actionError, qualityLine, reasonText } from '../../components/optimize/format'
import { locale, useT, type Key } from '../../i18n'
import { ago, formatSize } from '../../state/format'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { ClampedText } from '../../ui/ClampedText'
import { GroupedSection, ListRow, ListSelectRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { SegmentedControl } from '../../ui/SegmentedControl'
import { Sheet } from '../../ui/Sheet'
import { Spinner } from '../../ui/Spinner'
import { StatusRing, type RingState } from '../../ui/StatusRing'
import { SettingsBackLink } from './Manage'
import m from './Manage.module.css'
import styles from './OptimizeSuggestions.module.css'

/** How often the history is read again while the page is open. */
export const OPTIMIZE_POLL_MS = 5000
/** How many jobs a page holds once «Показать все» was pressed. */
const PAGE = 100
/** How many jobs the list shows at first. */
export const HISTORY_SHORT = 10
/** Where the compression page is: the way back from the history. */
export const COMPRESSION_PATH = '/manage/processing/compression'

/** What the history shows: every job that is over, or those that ended one way. */
export type HistoryFilter = 'over' | 'done' | 'skipped' | 'failed'
const FILTERS: HistoryFilter[] = ['over', 'done', 'skipped', 'failed']

/** The ring before a job: green for compressed, red for failed, grey for the rest (skipped, cancelled, restored). */
export function jobRing(j: OptimizeJob): RingState {
  if (j.state === 'done') return 'done'
  if (j.state === 'failed') return 'bad'
  return 'off'
}

type T = ReturnType<typeof useT>

/**
 * Whether a job's quality report is of its result: the server replaces the probes' report with the result's only once the
 * result is measured, so that is a finished job (done, reverted) or one left alone on the quality check itself (skipped
 * as 'quality'; a job from before that ended failed as 'quality'). A job that is still going, was cancelled, was skipped
 * any other way (a scene bigger than the source, not worth it) or failed (ffmpeg, verify) holds the probes' figures,
 * which describe no result.
 */
const reportsResult = (j: OptimizeJob): boolean =>
  j.state === 'done' || j.state === 'reverted' || ((j.state === 'failed' || j.state === 'skipped') && j.reason === 'quality')

/** A job's line: «1,2 ГБ → 640 МБ · −45 % · Готово · вчера · сходство 99,1 % · худшее 98,6 % на 29:10». The likeness is at
 * the end, for a job whose report is of its result (reportsResult) and that was measured (an old job and music have none).
 * A failure's error (ffmpeg's words, often a screenful) is not in it: it goes under the line, cut to two lines, the rest
 * behind «Подробнее» (ui/ClampedText). */
export function jobLine(j: OptimizeJob, t: T): string {
  const parts: string[] = []
  if (j.state === 'done' && j.sizeAfter > 0) {
    const saved = j.sizeBefore > 0 ? Math.round((1 - j.sizeAfter / j.sizeBefore) * 100) : 0
    parts.push(t('optimize.history.sizes', { before: formatSize(j.sizeBefore), after: formatSize(j.sizeAfter) }))
    if (saved > 0) parts.push(t('optimize.history.saved', { percent: `${saved} %` }))
  } else if (j.estAfter > 0) parts.push(t('optimize.history.sizesEst', { before: formatSize(j.sizeBefore), after: formatSize(j.estAfter) }))
  else if (j.sizeBefore > 0) parts.push(formatSize(j.sizeBefore))
  parts.push(t(`optimize.state.${j.state}` as Key))
  if (j.reason) parts.push(reasonText(j.reason, t))
  parts.push(ago(j.finishedAt ?? j.createdAt))
  if (j.canRevert && j.origUntil) parts.push(t('optimize.history.keptUntil', { date: new Date(j.origUntil).toLocaleDateString(locale(), { day: 'numeric', month: 'long' }) }))
  if (reportsResult(j)) parts.push(qualityLine(j.quality, t))
  return parts.filter(Boolean).join(' · ')
}

export function OptimizeHistory() {
  const t = useT()
  const [filter, setFilter] = useState<HistoryFilter>('over')
  // HISTORY_SHORT at first; «Показать все» a page of PAGE, «Показать ещё» the next
  const [limit, setLimit] = useState(HISTORY_SHORT)
  const [data, setData] = useState<OptimizeJobs | null>(null)
  // how many ended each way: the history's own answer carries them, whatever is shown
  const [counts, setCounts] = useState<OptimizeJobs['counts']>(undefined)
  const [error, setError] = useState('')
  // what the last action said (a refusal stays until the next one; a poll's answer is not a reason to hide it)
  const [problem, setProblem] = useState('')
  const [done, setDone] = useState('')
  const [busy, setBusy] = useState(0)
  const [confirm, setConfirm] = useState(false)

  useEffect(() => {
    document.title = `${t('optimize.history.title')} — ${APP_NAME}`
  }, [t])
  const load = useCallback(
    (signal?: AbortSignal) =>
      Promise.all([listOptimizeJobs({ state: filter, limit }, signal), filter === 'over' ? null : listOptimizeJobs({ state: 'over', limit: 1 }, signal)]).then(
        ([d, over]) => {
          setData(d)
          setCounts((over ?? d).counts)
          setError('')
        },
        (e: unknown) => !signal?.aborted && setError(errorText(e, t('optimize.history.loadFailed'))),
      ),
    [filter, limit, t],
  )
  usePolling(load, OPTIMIZE_POLL_MS, { key: `${filter}:${limit}` })

  const pick = (f: HistoryFilter) => {
    setFilter(f)
    setLimit(HISTORY_SHORT)
    setData(null)
  }

  const act = async (j: OptimizeJob, call: (id: number) => Promise<void>) => {
    setBusy(j.id)
    setDone('')
    setProblem('')
    try {
      await call(j.id)
      await load()
    } catch (e) {
      setProblem(actionError(e, t))
      // the job moved on (a 409): show it as it is now
      void load()
    } finally {
      setBusy(0)
    }
  }

  // «Повторить все»: every failed job queued again, one after another; one that
  // can no longer be (its file changed, a newer job took it) is passed over
  const retryAll = async () => {
    setBusy(-2)
    setDone('')
    setProblem('')
    let n = 0
    try {
      const failed = await listOptimizeJobs({ state: 'failed', limit: PAGE })
      for (const j of failed.jobs) {
        try {
          await retryOptimizeJob(j.id)
          n++
        } catch {
          // not_retryable / not_latest: the job stays as it is
        }
      }
      setDone(t('optimize.history.retriedAll', { count: n }))
    } catch (e) {
      setProblem(actionError(e, t))
    }
    await load()
    setBusy(0)
  }

  const purge = async () => {
    setBusy(-1)
    setProblem('')
    try {
      const r = await deleteOptimizeOriginals()
      setConfirm(false)
      setDone(t('optimize.history.deleted', { size: formatSize(r.freed) }))
      await load()
    } catch (e) {
      setConfirm(false)
      setProblem(errorText(e, t('optimize.history.deleteFailed')))
    } finally {
      setBusy(0)
    }
  }

  const row = (j: OptimizeJob) => (
    <ListRow
      key={j.id}
      leading={<StatusRing state={jobRing(j)} value={0} size={28} />}
      label={j.title}
      hint={
        <>
          {jobLine(j, t)}
          {j.error && <ClampedText text={j.error} title={j.title} mono />}
        </>
      }
      stack
    >
      {j.canRevert && (
        <Button size="small" variant="secondary" icon="restart" loading={busy === j.id} disabled={busy !== 0} onClick={() => void act(j, revertOptimizeJob)}>
          {t('optimize.revert')}
        </Button>
      )}
      {(j.state === 'failed' || j.state === 'skipped' || j.state === 'cancelled') && !j.superseded && (
        <Button size="small" variant="secondary" loading={busy === j.id} disabled={busy !== 0} onClick={() => void act(j, retryOptimizeJob)}>
          {t('optimize.history.retry')}
        </Button>
      )}
    </ListRow>
  )

  const pending = data?.totals.pendingOriginals ?? 0
  const count = (f: HistoryFilter) => (counts ? (f === 'over' ? (['done', 'failed', 'skipped', 'reverted', 'cancelled'] as const).reduce((n, s) => n + (counts[s] ?? 0), 0) : (counts[f] ?? 0)) : undefined)
  const shownCount = count(filter)
  const jobs = data?.jobs ?? []
  const failedCount = count('failed') ?? 0
  return (
    <section aria-labelledby="optimize-title">
      <SettingsBackLink to={COMPRESSION_PATH} label={t('optimize.page.title')} />
      <header className={m.header}>
        <h2 id="optimize-title" className={m.title}>
          {t('optimize.history.title')}
        </h2>
      </header>
      {/* the page's action is a row of a group, as iOS Settings has it: the destructive action in red */}
      <GroupedSection footer={pending > 0 ? t('optimize.history.deleteHint', { size: formatSize(pending) }) : undefined}>
        <ListSelectRow tone="destructive" label={t('optimize.history.deleteOriginals')} disabled={!data || busy !== 0} onSelect={() => setConfirm(true)} />
      </GroupedSection>
      <div className={styles.filter}>
        <SegmentedControl<HistoryFilter>
          label={t('optimize.history.filter')}
          segments={FILTERS.map((f) => ({ value: f, label: t(`optimize.history.filter.${f}` as Key) }))}
          value={filter}
          onChange={pick}
          fill
        />
      </div>
      {(error || problem) && <Notice tone="destructive">{problem || error}</Notice>}
      {done && (
        <p className={`${m.groupFoot} ${m.ok} ${m.footGap}`} role="status">
          {done}
        </p>
      )}
      {!data && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('optimize.history.loading')}
        </div>
      )}
      {data && jobs.length === 0 && <p className={m.groupFoot}>{t(filter === 'over' ? 'optimize.history.empty' : 'optimize.history.emptyFilter')}</p>}
      {data && jobs.length > 0 && (
        <>
          <GroupedSection
            title={shownCount !== undefined ? t(`optimize.history.section.${filter}` as Key, { count: shownCount }) : undefined}
            action={
              filter === 'failed' && failedCount > 0 ? (
                <Button variant="link" disabled={busy !== 0} loading={busy === -2} onClick={() => void retryAll()}>
                  {t('optimize.history.retryAll')}
                </Button>
              ) : undefined
            }
          >
            {jobs.map(row)}
            {limit === HISTORY_SHORT && jobs.length >= limit && (
              <ListSelectRow tone="accent" label={shownCount !== undefined ? t('optimize.queue.showAll', { count: shownCount }) : t('optimize.history.showAll')} onSelect={() => setLimit(PAGE)} />
            )}
          </GroupedSection>
          {limit > HISTORY_SHORT && jobs.length >= limit && (
            <div className={styles.more}>
              <Button size="small" variant="secondary" onClick={() => setLimit((n) => n + PAGE)}>
                {t('optimize.history.more')}
              </Button>
            </div>
          )}
        </>
      )}
      {confirm && (
        <Sheet
          title={t('optimize.history.deleteTitle')}
          message={pending > 0 ? t('optimize.history.deleteText', { size: formatSize(pending) }) : t('optimize.history.deleteTextNone')}
          icon={<Icon name="trash" size={34} strokeWidth={1.6} />}
          busy={busy === -1}
          onCancel={() => setConfirm(false)}
          actions={[
            { label: t('common.cancel'), kind: 'cancel', run: () => setConfirm(false) },
            { label: t('common.delete'), kind: 'destructive', disabled: pending === 0, run: () => void purge() },
          ]}
        />
      )}
    </section>
  )
}
