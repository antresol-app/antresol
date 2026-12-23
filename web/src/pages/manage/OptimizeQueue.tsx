// «В очереди» on «Сжатие» («Сейчас» while nothing waits behind the job that
// is being worked on): the jobs that are not over, as a
// transfer list of iOS 26's Files. A row is the file's name on one line;
// the one being worked on has a thin bar under it (its stage's progress),
// and under the bar its stage and percent («Подбор сцен · 2 %», while it
// encodes with what is left where there is room) on the left and its sizes
// on the right («10,5 → ≈1,9 ГБ»); a queued one its sizes alone (the
// section's name already says it waits): the source's alone («12,8 ГБ») until
// the job's probes have measured what it becomes («12,8 → ≈6,7 ГБ»), since the
// prior a queued video starts with is the same rough share for every film.
// Over the rows, while more than one job is in the run (what was queued since
// the queue was last empty), how far the run is: «Готово 18 из 235» with a
// bar, what is skipped and what is left («6 пропущено», «осталось ≈520 ГБ»).
// What the file is and
// what it becomes in full (bitrate, tier) is the suggestions' and the job's
// screen's, not the queue's. The grey ✕ centred on the row asks first
// («Остановить сжатие?»), then drops a queued job or stops the running one.
// Read again while the page is open (the queue moves), as the history is: a
// job that leaves it on its own (finished, failed) tells the page, whose
// counts of what is «Уже в очереди» change with it. A job cancelled shows
// «Отменяется…» until it is gone. Nothing queued: nothing shown.
// A queue is often hundreds of files: at rest the section shows what is being
// worked on and the next few (QUEUE_SHORT rows in all), each queued one with
// what it is and what it becomes («H.264 · 1080p → HEVC · …»), and
// «Показать все (38)» as its last row; opened, the whole queue a page at a
// time, and «Свернуть».
import { useCallback, useRef, useState } from 'react'
import { errorText } from '../../api/client'
import { cancelOptimizeJob, listOptimizeJobs, type OptimizeJob, type OptimizeJobs, type OptimizePhase, type OptimizeRun, type OptimizeSuggestion } from '../../api/optimize'
import { fileTitle, suggestionLine } from '../../components/optimize/fileText'
import { actionError, codecName, phaseName, sizesShort } from '../../components/optimize/format'
import { formatSize } from '../../state/format'
import { formatPercent, useT } from '../../i18n'
import { humanMinutes } from '../../player/timeline'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { IconButton } from '../../ui/IconButton'
import { GroupedSection, ListRow, ListSelectRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Sheet } from '../../ui/Sheet'
import styles from './OptimizeSuggestions.module.css'

/** How often the queue is read again while the page is open. */
export const QUEUE_POLL_MS = 5000
/** How many jobs show before «Показать ещё» (a queue can be thousands of files). */
export const QUEUE_PAGE = 50
/** How many jobs the section shows at rest: the one being worked on and the next ones; the rest behind «Показать все». */
export const QUEUE_SHORT = 5

type T = ReturnType<typeof useT>

/** The stage of a running job, its name and how far it is, 0–100; null from a server that does not tell it (or one this app does not know). */
export function jobPhase(j: OptimizeJob, t: T): { phase: OptimizePhase; name: string; percent: number } | null {
  const name = j.state === 'running' ? phaseName(j.phase, t) : ''
  if (!name || !j.phase) return null
  return { phase: j.phase, name, percent: Math.min(100, Math.max(0, Math.floor(j.phaseProgress ?? 0))) }
}

/** The line under a job that is being worked on: «Подбор качества · 40 %», «Сжатие · 37 %» and, while it encodes, what is left («осталось ≈ 12 мин»); from an older server «Сжимается · 37 % · …». */
export function jobStatus(j: OptimizeJob, t: T): { head: string; left: string } {
  if (j.state === 'swapping') return { head: t('optimize.state.swapping'), left: '' }
  if (j.state !== 'running') return { head: '', left: '' }
  const p = jobPhase(j, t)
  // the time left is the encode's: before it nothing says it, after it it is over
  const left = j.eta > 0 && (!p || p.phase === 'encode') ? t('optimize.queue.eta', { time: humanMinutes(Math.max(1, j.eta / 60)) }) : ''
  const head = p ? [p.name, formatPercent(p.percent)] : [t('optimize.state.running'), formatPercent(j.progress)]
  return { head: head.join(' · '), left }
}

/** How far the run is: the jobs over (compressed, skipped, failed) of all, and what is left of the files' size. */
export function runLine(r: OptimizeRun, t: T): { title: string; value: number; aside: string; left: string } {
  const over = Math.max(0, r.total - r.left)
  const aside = [r.skipped > 0 ? t('optimize.run.skipped', { count: r.skipped }) : '', r.failed > 0 ? t('optimize.run.failed', { count: r.failed }) : '']
  return {
    title: t('optimize.run.done', { done: over, total: r.total }),
    value: r.total > 0 ? over / r.total : 0,
    aside: aside.filter(Boolean).join(' · '),
    left: r.leftBytes > 0 ? t('optimize.run.left', { size: formatSize(r.leftBytes) }) : '',
  }
}

/** What a queued file is and what it becomes, short enough for a phone's line beside its size: «H.264 · 1080p → HEVC · 720p»;
 * music and a heavy audio track as the suggestions say them. */
export function queuedLine(f: OptimizeSuggestion, t: T): string {
  if (f.kind === 'audio' || f.audioOnly) return suggestionLine(f, t)
  const from = [codecName(f.codec), f.height > 0 ? `${f.height}p` : ''].filter(Boolean).join(' · ')
  const to = ['HEVC', f.outHeight > 0 && f.outHeight !== f.height ? `${f.outHeight}p` : ''].filter(Boolean).join(' · ')
  return from ? t('optimize.suggest.change', { from, to }) : to
}

/** The stage line: the time left in a part a phone leaves out, so the stage and the sizes keep one line there. */
function StatusText({ head, left }: { head: string; left: string }) {
  return (
    <>
      {head}
      {left && <span className={styles.eta}> · {left}</span>}
    </>
  )
}

/** A file's name with the show's year (« (2013)») in a part a phone leaves out, where the name has less room. */
function JobTitle({ text }: { text: string }) {
  const m = /^(.*?)( \(\d{4}\))( · .*)$/.exec(text)
  if (!m) return text
  return (
    <>
      {m[1]}
      <span className={styles.year}>{m[2]}</span>
      {m[3]}
    </>
  )
}

export function OptimizeQueue({ refreshKey = 0, onChanged }: { refreshKey?: number; onChanged?: () => void }) {
  const t = useT()
  const [limit, setLimit] = useState(QUEUE_PAGE)
  // «Показать все»: the whole queue, not the next few
  const [all, setAll] = useState(false)
  const [data, setData] = useState<OptimizeJobs | null>(null)
  const [error, setError] = useState('')
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(0)
  // the job whose ✕ was pressed: «Остановить сжатие?» asks first
  const [ask, setAsk] = useState(0)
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
  // the asked job as the queue has it now: one that left the queue (finished, failed) closes the question, and
  // one that started meanwhile is asked about as running
  // the run's progress: only for a run of more than one job (one job's row says it all)
  const run = data?.run && data.run.total > 1 ? runLine(data.run, t) : null
  const asked = ask !== 0 && jobs.find((j) => j.id === ask && (j.state === 'queued' || j.state === 'running') && !cancelled.has(j.id))
  // at rest: what is worked on and the next ones; every running job stays in sight however many there are
  const working = jobs.filter((j) => j.state !== 'queued').length
  const shown = all ? jobs : jobs.slice(0, Math.max(QUEUE_SHORT, working))
  const hidden = total - shown.length
  return (
    <>
      {(error || problem) && (
        <Notice tone="destructive" className={styles.notice} actions={error ? <Button size="small" variant="secondary" onClick={() => void load()}>{t('optimize.history.retry')}</Button> : undefined}>
          {problem || error}
        </Notice>
      )}
      {jobs.length > 0 && (
        <GroupedSection title={t(working === total ? 'tasks.now.title' : 'optimize.queue.title')} className={styles.queueGap} footer={all && total > jobs.length ? t('optimize.queue.shown', { shown: jobs.length, total }) : undefined}>
          {run && (
            <ListRow
              label={<span className={styles.runTitle}>{run.title}</span>}
              progress={{ value: run.value, label: t('optimize.run.progress', { done: run.title }) }}
              status={run.aside || undefined}
              statusEnd={run.left || undefined}
            />
          )}
          {shown.map((j) => {
            const label = j.file ? fileTitle(j.file) : j.title
            const stopping = cancelled.has(j.id)
            const phase = jobPhase(j, t)
            // the prior a queued video starts with is no figure to show: the source's size alone until the job measured its own
            const sizes = sizesShort(j.sizeBefore, j.estProbed ? j.estAfter : 0, t)
            const waits = j.state === 'queued' && !stopping
            // a queued one: what it is and what it becomes, then its sizes (and the saving once its probes measured it)
            const saving = j.estProbed && j.sizeBefore > 0 && j.estAfter > 0 && j.estAfter < j.sizeBefore ? Math.round((1 - j.estAfter / j.sizeBefore) * 100) : 0
            // a queued one is two lines: its name, then its size and what it becomes; once its probes measured it, a third
            // with the saving and the sizes
            const what = [saving > 0 ? '' : sizes, j.file ? queuedLine(j.file, t) : ''].filter(Boolean).join(' · ')
            return (
              <ListRow
                key={j.id}
                label={<JobTitle text={label} />}
                clamp
                hint={waits ? what || undefined : undefined}
                progress={
                  j.state === 'running'
                    ? { value: (phase ? phase.percent : j.progress) / 100, label: phase ? t('optimize.queue.phaseProgress', { phase: phase.name, percent: formatPercent(phase.percent) }) : t('optimize.queue.progress', { title: label }) }
                    : undefined
                }
                status={waits ? (saving > 0 ? t('optimize.queue.saving', { percent: saving }) : undefined) : stopping ? t('optimize.queue.cancelling') : <StatusText {...jobStatus(j, t)} />}
                statusEnd={waits && saving === 0 ? undefined : sizes}
                accessory={
                  (j.state === 'queued' || j.state === 'running') && (
                    <IconButton icon="close" size="xs" tone="secondary" label={t('optimize.queue.cancel', { title: label })} loading={busy === j.id} disabled={busy !== 0 || stopping} onClick={() => setAsk(j.id)} />
                  )
                }
              />
            )
          })}
          {!all && hidden > 0 && <ListSelectRow tone="accent" label={t('optimize.queue.showAll', { count: total })} onSelect={() => setAll(true)} />}
          {all && total > QUEUE_SHORT && <ListSelectRow tone="accent" label={t('optimize.queue.showLess')} onSelect={() => setAll(false)} />}
        </GroupedSection>
      )}
      {asked && (
        <Sheet
          title={t('optimize.queue.stopTitle')}
          message={t(asked.state === 'running' ? 'optimize.queue.stopRunning' : 'optimize.queue.stopQueued')}
          onCancel={() => setAsk(0)}
          actions={[
            { label: t('common.cancel'), kind: 'cancel', run: () => setAsk(0) },
            {
              label: t('optimize.queue.stop'),
              kind: 'destructive',
              run: () => {
                setAsk(0)
                void cancel(asked)
              },
            },
          ]}
        />
      )}
      {all && total > jobs.length && (
        <div className={styles.more}>
          <Button size="small" variant="secondary" onClick={() => setLimit((n) => n + QUEUE_PAGE)}>
            {t('optimize.history.more')}
          </Button>
        </div>
      )}
    </>
  )
}
