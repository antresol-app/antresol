// «В очереди» on «Предложения для сжатия»: the jobs that are not over, as
// cards like the suggestions' (the file's name, what it is → what it becomes,
// the sizes). The one being worked on has its stage («Подбор сцен», «Подбор
// качества», «Сжатие», «Проверка»), that stage's percent and progress bar,
// and while it encodes what is left, as the server's worker reports them (a
// server that tells no stage: the encode's alone, «Сжимается»); «Отменить» drops a
// queued job or stops the running one. Read again while the page is open
// (the queue moves), as the history is: a job that leaves it on its own
// (finished, failed) tells the page, whose counts of what is «Уже в очереди»
// change with it. A job cancelled shows «Отменяется…» until it is gone.
// Nothing queued: nothing shown.
import { useCallback, useRef, useState } from 'react'
import { errorText } from '../../api/client'
import { cancelOptimizeJob, listOptimizeJobs, type OptimizeJob, type OptimizeJobs, type OptimizePhase } from '../../api/optimize'
import { fileTitle, suggestionLine } from '../../components/optimize/fileText'
import { actionError, phaseName } from '../../components/optimize/format'
import { formatPercent, useT } from '../../i18n'
import { humanMinutes } from '../../player/timeline'
import { formatSize } from '../../state/format'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { GroupedSection, ListRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { ProgressBar } from '../../ui/ProgressBar'
import styles from './OptimizeSuggestions.module.css'

/** How often the queue is read again while the page is open. */
export const QUEUE_POLL_MS = 5000
/** How many jobs show before «Показать ещё» (a queue can be thousands of files). */
export const QUEUE_PAGE = 50

type T = ReturnType<typeof useT>

/** The stage of a running job, its name and how far it is, 0–100; null from a server that does not tell it (or one this app does not know). */
export function jobPhase(j: OptimizeJob, t: T): { phase: OptimizePhase; name: string; percent: number } | null {
  const name = j.state === 'running' ? phaseName(j.phase, t) : ''
  if (!name || !j.phase) return null
  return { phase: j.phase, name, percent: Math.min(100, Math.max(0, Math.floor(j.phaseProgress ?? 0))) }
}

/** The line under a job that is being worked on: «Подбор качества · 40 %», «Сжатие · 37 % · осталось ≈ 12 мин»; from an older server «Сжимается · 37 % · …». */
export function jobStatus(j: OptimizeJob, t: T): string {
  if (j.state === 'swapping') return t('optimize.state.swapping')
  if (j.state !== 'running') return ''
  const p = jobPhase(j, t)
  // the time left is the encode's: before it nothing says it, after it it is over
  const left = j.eta > 0 && (!p || p.phase === 'encode') ? humanMinutes(Math.max(1, j.eta / 60)) : ''
  const head = p ? [p.name, formatPercent(p.percent)] : [t('optimize.state.running'), formatPercent(j.progress)]
  return [...head, left ? t('optimize.queue.eta', { time: left }) : ''].filter(Boolean).join(' · ')
}

export function OptimizeQueue({ refreshKey = 0, onChanged }: { refreshKey?: number; onChanged?: () => void }) {
  const t = useT()
  const [limit, setLimit] = useState(QUEUE_PAGE)
  const [data, setData] = useState<OptimizeJobs | null>(null)
  const [error, setError] = useState('')
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(0)
  // the jobs a cancel was sent for, until the queue no longer lists them (a running encode takes a moment to stop)
  const [cancelled, setCancelled] = useState<Set<number>>(new Set())
  // the jobs of the last answer: one that is missing from the next left the queue
  const seen = useRef<Set<number> | null>(null)
  const changed = useRef(onChanged)
  changed.current = onChanged

  const load = useCallback(
    (signal?: AbortSignal) =>
      listOptimizeJobs({ state: 'active', limit }, signal).then(
        (d) => {
          setData(d)
          setError('')
          const ids = new Set(d.jobs.map((j) => j.id))
          if (seen.current && [...seen.current].some((id) => !ids.has(id))) changed.current?.()
          seen.current = ids
          setCancelled((c) => (c.size === 0 ? c : new Set([...c].filter((id) => ids.has(id)))))
        },
        (e: unknown) => !signal?.aborted && setError(errorText(e, t('optimize.queue.loadFailed'))),
      ),
    [limit, t],
  )
  usePolling(load, QUEUE_POLL_MS, { key: `${limit}:${refreshKey}` })

  const cancel = async (j: OptimizeJob) => {
    setBusy(j.id)
    setProblem('')
    try {
      await cancelOptimizeJob(j.id)
      setCancelled((c) => new Set(c).add(j.id))
      await load()
    } catch (e) {
      setProblem(actionError(e, t))
      // the job moved on (a 409): show it as it is now
      void load()
    } finally {
      setBusy(0)
    }
  }

  // a queued job that was cancelled is gone as far as the page is concerned, whatever an answer still in flight says
  const jobs = (data?.jobs ?? []).filter((j) => !(j.state === 'queued' && cancelled.has(j.id)))
  const dropped = (data?.jobs.length ?? 0) - jobs.length
  // the running ones are not in the queue's count
  const total = Math.max((data?.totals.queued ?? 0) - dropped, 0) + jobs.filter((j) => j.state !== 'queued').length
  return (
    <>
      {(error || problem) && (
        <Notice tone="destructive" className={styles.notice} actions={error ? <Button size="small" variant="secondary" onClick={() => void load()}>{t('optimize.history.retry')}</Button> : undefined}>
          {problem || error}
        </Notice>
      )}
      {jobs.length > 0 && (
        <GroupedSection title={t('optimize.queue.title')} className={styles.queueGap} footer={total > jobs.length ? t('optimize.queue.shown', { shown: jobs.length, total }) : undefined}>
          {jobs.map((j) => {
            const f = j.file
            const label = f ? fileTitle(f) : j.title
            const stopping = cancelled.has(j.id)
            const phase = jobPhase(j, t)
            return (
              <ListRow key={j.id} label={label} hint={f ? suggestionLine(f, t) : undefined} status={(stopping ? t('optimize.queue.cancelling') : jobStatus(j, t)) || undefined} stack>
                <div className={styles.nums}>
                  <span className={styles.after}>{t('optimize.history.sizesEst', { before: formatSize(j.sizeBefore), after: formatSize(j.estAfter) })}</span>
                  {j.sizeBefore > 0 && j.estAfter > 0 && (
                    <span className={styles.saving}>{t('optimize.suggest.saving', { size: formatSize(Math.max(j.sizeBefore - j.estAfter, 0)), percent: Math.round((Math.max(j.sizeBefore - j.estAfter, 0) / j.sizeBefore) * 100) })}</span>
                  )}
                  {j.state === 'running' && <ProgressBar value={(phase ? phase.percent : j.progress) / 100} label={phase ? t('optimize.queue.phaseProgress', { phase: phase.name, percent: formatPercent(phase.percent) }) : t('optimize.queue.progress', { title: label })} className={styles.jobProgress} />}
                </div>
                {(j.state === 'queued' || j.state === 'running') && (
                  <Button size="small" variant="secondary" loading={busy === j.id} disabled={busy !== 0 || stopping} onClick={() => void cancel(j)}>
                    {t('optimize.history.cancel')}
                  </Button>
                )}
              </ListRow>
            )
          })}
        </GroupedSection>
      )}
      {total > jobs.length && (
        <div className={styles.more}>
          <Button size="small" variant="secondary" onClick={() => setLimit((n) => n + QUEUE_PAGE)}>
            {t('optimize.history.more')}
          </Button>
        </div>
      )}
    </>
  )
}
