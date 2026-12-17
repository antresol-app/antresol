// «Управление → Сжатие»: the optimizer's jobs, newest first — the title,
// what the file was and became (or is estimated to), the state and the
// reason it was left alone or failed, and when. A finished job whose original
// is still kept has «Вернуть оригинал»; a failed, skipped or cancelled one
// «Повторить»; a queued or running one «Отменить». At the top: what has been
// freed (the card of components/optimize/SavingsCard.tsx) and «Удалить
// сохранённые оригиналы сейчас» (it gives up every undo at once, so it asks).
// Read again while the page is open (the queue moves).
// Its own endpoints (/api/admin/optimize/*), not the settings object.
import { useCallback, useEffect, useRef, useState } from 'react'
import { APP_NAME } from '../../brand'
import { errorText } from '../../api/client'
import {
  cancelOptimizeJob,
  deleteOptimizeOriginals,
  listOptimizeJobs,
  retryOptimizeJob,
  revertOptimizeJob,
  type OptimizeJob,
  type OptimizeJobs,
} from '../../api/optimize'
import { Icon } from '../../components/Icon'
import { actionError, qualityLine, reasonText } from '../../components/optimize/format'
import { SavingsCard } from '../../components/optimize/SavingsCard'
import { locale, useT, type Key } from '../../i18n'
import { ago, formatSize } from '../../state/format'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { ClampedText } from '../../ui/ClampedText'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Sheet } from '../../ui/Sheet'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'

/** How often the queue is read again while the page is open. */
export const OPTIMIZE_POLL_MS = 5000
/** How many jobs a page holds. */
const PAGE = 100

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
  const [limit, setLimit] = useState(PAGE)
  const [data, setData] = useState<OptimizeJobs | null>(null)
  // the failed jobs, read on their own: they stand over the history, however old
  const [failed, setFailed] = useState<OptimizeJob[]>([])
  const [error, setError] = useState('')
  // what the last action said (a refusal stays until the next one; a poll's answer is not a reason to hide it)
  const [problem, setProblem] = useState('')
  const [done, setDone] = useState('')
  const [busy, setBusy] = useState(0)
  const [confirm, setConfirm] = useState(false)
  // the card of what compression saved is read again when an action of this page is done, with the list
  const [savingsTick, setSavingsTick] = useState(0)

  useEffect(() => {
    document.title = `${t('optimize.history.title')} — ${APP_NAME}`
  }, [t])
  const load = useCallback(
    (signal?: AbortSignal) =>
      Promise.all([listOptimizeJobs({ limit }, signal), listOptimizeJobs({ state: 'failed', limit: PAGE }, signal)]).then(
        ([d, f]) => {
          setData(d)
          setFailed(f.jobs)
          setError('')
        },
        (e: unknown) => !signal?.aborted && setError(errorText(e, t('optimize.history.loadFailed'))),
      ),
    [limit, t],
  )
  usePolling(load, OPTIMIZE_POLL_MS, { key: limit })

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
      setSavingsTick((n) => n + 1)
    }
  }

  // «Повторить все»: every failed job queued again, one after another; one that
  // can no longer be (its file changed, a newer job took it) is passed over
  const retryAll = async () => {
    setBusy(-2)
    setDone('')
    setProblem('')
    let n = 0
    for (const j of failed) {
      try {
        await retryOptimizeJob(j.id)
        n++
      } catch {
        // not_retryable / not_latest: the job stays as it is
      }
    }
    setDone(t('optimize.history.retriedAll', { count: n }))
    await load()
    setBusy(0)
    setSavingsTick((k) => k + 1)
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
      setSavingsTick((n) => n + 1)
    }
  }

  const row = (j: OptimizeJob) => (
          <ListRow
            key={j.id}
            label={j.title}
            hint={
              <>
                {jobLine(j, t)}
                {j.error && <ClampedText text={j.error} title={j.title} mono />}
              </>
            }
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
            {(j.state === 'queued' || j.state === 'running') && (
              <Button size="small" variant="secondary" loading={busy === j.id} disabled={busy !== 0} onClick={() => void act(j, cancelOptimizeJob)}>
                {t('optimize.history.cancel')}
              </Button>
            )}
          </ListRow>
  )

  const totals = data?.totals
  const pending = totals?.pendingOriginals ?? 0
  // a job that finished, or an original that went, while the page is open moves the totals: the card follows the list
  const seen = totals ? `${totals.freed}:${totals.pendingSaving}:${totals.nextPurge}` : ''
  const lastSeen = useRef('')
  useEffect(() => {
    if (seen && lastSeen.current && lastSeen.current !== seen) setSavingsTick((n) => n + 1)
    if (seen) lastSeen.current = seen
  }, [seen])
  return (
    <section aria-labelledby="optimize-title">
      <header className={m.header}>
        <h2 id="optimize-title" className={m.title}>
          {t('optimize.history.title')}
        </h2>
      </header>
      <SavingsCard refreshKey={savingsTick} />
      {/* the page's two actions are rows of a group, as iOS Settings has them
          (a way to another screen, and the destructive action in red), not two
          capsules stacked over the page */}
      <GroupedSection>
        <ListLinkRow icon="collapse" tint="green" label={t('optimize.suggest.title')} to="/manage/optimize/suggestions" />
        <ListSelectRow tone="destructive" label={t('optimize.history.deleteOriginals')} disabled={!data || busy !== 0} onSelect={() => setConfirm(true)} />
      </GroupedSection>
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
      {failed.length > 0 && (
        <GroupedSection
          title={t('optimize.history.failedTitle', { count: failed.length })}
          action={
            <Button variant="link" disabled={busy !== 0} loading={busy === -2} onClick={() => void retryAll()}>
              {t('optimize.history.retryAll')}
            </Button>
          }
        >
          {failed.map(row)}
        </GroupedSection>
      )}
      {data && data.jobs.length === 0 && <p className={m.groupFoot}>{t('optimize.history.empty')}</p>}
      {data && data.jobs.length > 0 && (
        <>
          <GroupedSection>
            {data.jobs.filter((j) => j.state !== 'failed').map(row)}
          </GroupedSection>
          {data.jobs.length >= limit && (
            <div>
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
