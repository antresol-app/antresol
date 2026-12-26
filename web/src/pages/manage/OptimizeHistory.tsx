// «Обработка медиатеки → Сжатие → История сжатия»: the jobs that are over,
// the one that ended last first — each with its state's ring (green check:
// compressed; red «!»: failed; grey: skipped, cancelled, the original
// restored), the title and what it saved or how it ended. A row opens the
// job's sheet: the sizes, when, until when the original is kept, the likeness,
// the reason (the encoder's own words behind «Подробнее»), and what can be done with it. A segmented
// control over the list picks what is shown: all of them, the compressed, the
// skipped, the failed (each with its count). A short list at first
// (HISTORY_SHORT rows), the rest behind «Показать все». A finished job whose
// original is still kept has «Вернуть оригинал»; a failed, skipped or
// cancelled one «Повторить»; the failed ones together «Повторить все». At the
// top «Удалить сохранённые оригиналы сейчас» (it gives up every undo at once,
// so it asks). The jobs still queued or running are the compression page's
// queue, not the history. Over it all, what compression saved day by day and on
// each disk (SavingsCard). Read again while the page is open.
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
import { SavingsCard } from '../../components/optimize/SavingsCard'
import { fileTitle } from '../../components/optimize/fileText'
import { actionError, qualityFacts, reasonText } from '../../components/optimize/format'
import { locale, useT, type Key } from '../../i18n'
import { ago, formatSize } from '../../state/format'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { TextSheet } from '../../ui/ClampedText'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../../ui/List'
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

const capital = (s: string) => s.charAt(0).toLocaleUpperCase(locale()) + s.slice(1)

/** What a job saved of its file, percent; 0 when it saved nothing. */
const savedPct = (j: OptimizeJob) => (j.state === 'done' && j.sizeAfter > 0 && j.sizeBefore > 0 ? Math.max(0, Math.round((1 - j.sizeAfter / j.sizeBefore) * 100)) : 0)

/** What a compressed file saved («−45 %»); how the others ended is their ring's and the sheet's. */
export function jobValue(j: OptimizeJob, t: T): string {
  const saved = savedPct(j)
  return saved > 0 ? t('optimize.history.saved', { percent: t('optimize.percent', { n: saved }) }) : ''
}

/** A job's sheet: the file before and after, why it was left alone, when, until when the original is kept, the likeness. */
export function jobFacts(j: OptimizeJob, t: T): { label: string; value: string }[] {
  const out: { label: string; value: string }[] = []
  const add = (label: Key, value: string) => value && out.push({ label: t(label), value })
  add('tasks.status', t(`optimize.state.${j.state}` as Key))
  if (j.sizeBefore > 0) {
    // a file left as it was has one size: an estimate beside it would read as the result
    const after = j.state === 'done' ? j.sizeAfter : 0
    add('optimize.history.size', after > 0 ? t('optimize.history.sizes', { before: formatSize(j.sizeBefore), after: formatSize(after) }) : formatSize(j.sizeBefore))
  }
  add('optimize.history.when', capital(ago(j.finishedAt ?? j.createdAt)))
  if (j.canRevert && j.origUntil) add('optimize.history.kept', new Date(j.origUntil).toLocaleDateString(locale(), { day: 'numeric', month: 'long' }))
  const quality = reportsResult(j) ? qualityFacts(j.quality, t) : null
  if (quality) {
    add('optimize.quality', quality.mean)
    add('optimize.history.worst', quality.worst)
  }
  return out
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
  // the job whose sheet is open
  const [open, setOpen] = useState<OptimizeJob | null>(null)
  const [details, setDetails] = useState(false)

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
      setOpen(null)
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
    <ListLinkRow
      key={j.id}
      leading={<StatusRing state={jobRing(j)} value={0} size={28} />}
      label={fileTitle(j)}
      value={jobValue(j, t)}
      onOpen={() => setOpen(j)}
    />
  )
  // the opened job as the list has it now
  const shown = open && (data?.jobs.find((j) => j.id === open.id) ?? open)
  const again = shown && (shown.state === 'failed' || shown.state === 'skipped' || shown.state === 'cancelled') && !shown.superseded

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
      <SavingsCard />
      {/* the page's action is a row of a group, as iOS Settings has it: the destructive action in red */}
      <GroupedSection>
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
      {shown && (
        <Sheet
          title={fileTitle(shown)}
          size="wide"
          message={shown.reason ? reasonText(shown.reason, t) : undefined}
          role="dialog"
          busy={busy === shown.id}
          onCancel={() => setOpen(null)}
          actions={[
            { label: t('common.close'), kind: 'cancel', run: () => setOpen(null) },
            ...(shown.canRevert ? [{ label: t('optimize.revert'), kind: 'primary' as const, disabled: busy !== 0, run: () => void act(shown, revertOptimizeJob) }] : []),
            ...(again ? [{ label: t('optimize.history.retry'), kind: 'primary' as const, disabled: busy !== 0, run: () => void act(shown, retryOptimizeJob) }] : []),
          ]}
        >
          <GroupedSection>
            {jobFacts(shown, t).map((f) => (
              <ListRow key={f.label} label={f.label} value={f.value} />
            ))}
            {shown.error && <ListLinkRow label={t('common.details')} onOpen={() => setDetails(true)} />}
          </GroupedSection>
        </Sheet>
      )}
      {shown?.error && details && <TextSheet title={fileTitle(shown)} text={shown.error} mono onClose={() => setDetails(false)} />}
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
