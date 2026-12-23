// «Обработка медиатеки → Сжатие», laid out as «Хранилище» of an iPhone: at the
// top what compression has saved and one bar of the library by the state its
// files are in (LibraryCard), under it a row for each state with its colour,
// how many files and how big; a row opens the files in it, each with its
// reason (OptimizeSkipped). Then what is being compressed (OptimizeQueue), and
// the ways on: the history with what today saved, the settings with the chosen
// quality, when the library is compressed next («Запустить сейчас» while jobs
// wait for it), and «Проверить сейчас»: the states are worked out again from
// the files as they are on the disk now. The one line under that group says
// what the last press came to.
// Last, only when there are any, the files the rules would take now (the
// server's own judgement, from the stored media info: nothing is probed
// here), the biggest saving first: a few or all are picked and queued as a
// hand pick. With the video rule off nothing is taken by itself, so the list
// says it is an offer (what re-encoding to HEVC would give) and the queue
// names that choice.
// Its own endpoint (/api/admin/optimize/suggestions).
import { useCallback, useEffect, useMemo, useState } from 'react'
import { APP_NAME } from '../../brand'
import { errorText } from '../../api/client'
import { enqueueOptimize, getOptimizeSuggestions, type OptimizeSuggestion, type OptimizeSuggestions as Suggestions } from '../../api/optimize'
import { fileTitle } from '../../components/optimize/fileText'
import { nextRunText, reasonText, skipGroups, type SkipGroup } from '../../components/optimize/format'
import { LibraryCard } from '../../components/optimize/LibraryCard'
import { useSavings } from '../../components/optimize/SavingsCard'
import { locale, useT, type Key } from '../../i18n'
import { formatSize } from '../../state/format'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Spinner } from '../../ui/Spinner'
import { SettingsBackLink } from './Manage'
import m from './Manage.module.css'
import { OptimizeQueue } from './OptimizeQueue'
import { queueAction, queueText, useTasks } from './Tasks'
import { OptimizeSkipped } from './OptimizeSkipped'
import styles from './OptimizeSuggestions.module.css'

/** How many rows show before «Показать ещё» (a library is thousands of files). */
export const SUGGEST_PAGE = 100
/** Where «Обработка медиатеки» is: the way back. */
export const PROCESSING_PATH = '/manage/processing'
/** Where the history is. */
export const HISTORY_PATH = '/manage/processing/compression/history'

type T = ReturnType<typeof useT>

/** The groups whose name does not say why they are left out. */
const HINTED: SkipGroup['id'][] = ['held', 'tried', 'unprobed']

/** What a group of the files that are left out means, at the top of its list; '' when its name says it, «Прочее» names its reasons. */
export function groupHint(g: SkipGroup, t: T): string {
  if (g.id === 'other') return g.codes.map(([code, n]) => `${reasonText(code, t)} — ${n}`).join(', ')
  return HINTED.includes(g.id) ? t(`optimize.suggest.group.${g.id}.hint` as Key) : ''
}

/** A time of day as the clock shows it: «19:20». */
const clockTime = (d: Date) => d.toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' })

/** The colour of the files the rules would take now: between what is done and what waits in the queue. */
const OFFERED = 'var(--indigo)'

/** A state's dot, where a row's icon stands. */
const StateDot = ({ color }: { color: string }) => (
  <span className={styles.state} aria-hidden>
    <span className={styles.stateDot} style={{ background: color }} />
  </span>
)

/** How many files a state has, and how big they are. */
const StateValue = ({ id, count, bytes }: { id: string; count: number; bytes: number }) => (
  <span className={styles.stateValue} data-testid={`optimize-suggest-left-${id}`}>
    <span className={bytes > 0 ? styles.stateCount : undefined}>{count.toLocaleString(locale())}</span>
    {bytes > 0 && (
      <>
        <span className={styles.stateCount}> · </span>
        {formatSize(bytes)}
      </>
    )}
  </span>
)

/** What the settings compress to: «Баланс, 1080p». */
export function settingsValue(d: Suggestions, t: T): string {
  if (!d.videoRule) return d.musicRule ? 'MP3' : t('tasks.state.off')
  const { quality, maxHeight } = d.videoParams
  return [quality && t(`optimize.quality.${quality}.short`), maxHeight > 0 && `${maxHeight}p`].filter(Boolean).join(', ')
}

export function OptimizeSuggestions() {
  const t = useT()
  const [data, setData] = useState<Suggestions | null>(null)
  const [error, setError] = useState('')
  const [problem, setProblem] = useState('')
  const [done, setDone] = useState('')
  const [picked, setPicked] = useState<Set<number>>(new Set())
  const [shown, setShown] = useState(SUGGEST_PAGE)
  const [busy, setBusy] = useState(false)
  // the queue is read again after something was queued; the group whose files are open
  const [queueTick, setQueueTick] = useState(0)
  const [open, setOpen] = useState<SkipGroup | null>(null)
  // «Проверить сейчас»: running, and when the last one ended with how many it offers
  const [checking, setChecking] = useState(false)
  const [checked, setChecked] = useState<{ at: Date; count: number } | null>(null)

  useEffect(() => {
    document.title = `${t('optimize.page.title')} — ${APP_NAME}`
  }, [t])

  const load = useCallback(
    (signal?: AbortSignal) => {
      setError('')
      return getOptimizeSuggestions(signal).then(
        (d) => {
          setData(d)
          // what left the list (queued, changed) is no longer picked
          setPicked((p) => new Set([...p].filter((id) => d.files.some((f) => f.fileId === id))))
        },
        (e: unknown) => !signal?.aborted && setError(errorText(e, t('optimize.suggest.loadFailed'))),
      )
    },
    [t],
  )
  useEffect(() => {
    const ac = new AbortController()
    void load(ac.signal)
    return () => ac.abort()
  }, [load])

  const files = data?.files ?? []
  const savingOf = (f: OptimizeSuggestion) => Math.max(f.size - f.estBytes, 0)
  const pickedFiles = useMemo(() => files.filter((f) => picked.has(f.fileId)), [files, picked])
  const pickedSaving = pickedFiles.reduce((n, f) => n + savingOf(f), 0)
  const groups = data ? skipGroups(data.skipped, data.skippedBytes) : []
  const savings = useSavings(queueTick)
  const today = savings.data?.days?.at(-1)
  const tasks = useTasks()
  const waiting = tasks.view?.workers?.find((w) => w.id === 'optimize')?.queue
  const action = queueAction(waiting)
  // what holds the jobs up now, else when the window opens
  const next = waiting?.state === 'queued' || waiting?.state === 'playback' ? queueText(waiting, t) : data?.next ? nextRunText(data.next, t) : ''
  // the bar's parts and the rows under it: the states, and what the rules would take after what is done
  const parts = groups.map((g) => ({ id: g.id as string, label: t(`optimize.suggest.group.${g.id}` as Key), bytes: g.bytes, count: g.count, color: g.color, open: () => setOpen(g) }))
  const offered = files.length > 0 ? [{ id: 'offered', label: t('optimize.suggest.group.offered'), bytes: data?.bytes ?? 0, count: files.length, color: OFFERED, open: undefined }] : []
  const settled = parts.filter((p) => p.id === 'compressed' || p.id === 'efficient').length
  const states = [...parts.slice(0, settled), ...offered, ...parts.slice(settled)]

  const pick = (id: number, on: boolean) =>
    setPicked((p) => {
      const next = new Set(p)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })
  const pickAll = (on: boolean) => setPicked(on ? new Set(files.map((f) => f.fileId)) : new Set())

  // the suggestions are worked out again from the files as they are now (the server judges them anew on every ask)
  const recheck = async () => {
    setChecking(true)
    setProblem('')
    setDone('')
    try {
      const d = await getOptimizeSuggestions()
      setData(d)
      setError('')
      setPicked((p) => new Set([...p].filter((id) => d.files.some((f) => f.fileId === id))))
      setChecked({ at: new Date(), count: d.files.length })
      setQueueTick((n) => n + 1)
    } catch (e) {
      setProblem(errorText(e, t('optimize.suggest.loadFailed')))
    } finally {
      setChecking(false)
    }
  }

  const queue = async () => {
    if (!data || pickedFiles.length === 0) return
    setBusy(true)
    setProblem('')
    setDone('')
    try {
      // with the video rule off the settings would call the videos "already fine": the offer's own choice goes with them
      const params = data.preview && pickedFiles.some((f) => f.kind === 'video') ? data.videoParams : undefined
      const r = await enqueueOptimize({ scope: { fileIds: pickedFiles.map((f) => f.fileId) }, params })
      setDone(t(r.queued > 0 ? 'optimize.queued' : 'optimize.queued.none', { count: r.queued }))
      setChecked(null)
      setPicked(new Set())
      setQueueTick((n) => n + 1)
      await load()
    } catch (e) {
      setProblem(errorText(e, t('optimize.sheet.failed')))
    } finally {
      setBusy(false)
    }
  }

  const allPicked = files.length > 0 && picked.size === files.length
  // what the last press came to: one line, never two
  const said = checking ? t('optimize.recheck.running') : checked ? t(checked.count > 0 ? 'optimize.recheck.found' : 'optimize.recheck.none', { time: clockTime(checked.at) }) : done
  return (
    <section aria-labelledby="optimize-suggest-title">
      <SettingsBackLink to={PROCESSING_PATH} label={t('manage.section.processing')} />
      <header className={m.header}>
        <h2 id="optimize-suggest-title" className={m.title}>
          {t('optimize.page.title')}
        </h2>
      </header>
      <LibraryCard savings={savings.data} failed={savings.failed} parts={states} />
      {(error || problem) && (
        <Notice tone="destructive" className={styles.notice} actions={error ? <Button size="small" variant="secondary" onClick={() => void load()}>{t('optimize.history.retry')}</Button> : undefined}>
          {problem || error}
        </Notice>
      )}
      {!data && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('optimize.suggest.loading')}
        </div>
      )}
      {states.length > 0 && (
        <GroupedSection>
          {states.map((p) =>
            p.open ? (
              <ListLinkRow key={p.id} leading={<StateDot color={p.color} />} label={p.label} value={<StateValue {...p} />} onOpen={p.open} />
            ) : (
              <ListRow key={p.id} leading={<StateDot color={p.color} />} label={p.label} value={<StateValue {...p} />} />
            ),
          )}
        </GroupedSection>
      )}
      <OptimizeQueue refreshKey={queueTick} onChanged={() => void load()} />
      {tasks.problem && <Notice tone="destructive" className={styles.notice}>{tasks.problem}</Notice>}
      <GroupedSection className={styles.links} footer={said ? <span role="status">{said}</span> : undefined}>
        <ListLinkRow
          icon="updates"
          tint="orange"
          label={t('optimize.history')}
          value={today ? (today.saved + today.kept > 0 ? t('optimize.history.today', { size: formatSize(today.saved + today.kept) }) : t('optimize.history.todayNone')) : undefined}
          to={HISTORY_PATH}
        />
        <ListLinkRow icon="cpu" tint="gray" label={t('optimize.suggest.settings')} value={data ? settingsValue(data, t) : undefined} to="/manage/settings/processing/compression" />
        {next && <ListRow label={t('optimize.next')} value={next} />}
        {action && <ListSelectRow tone="accent" label={t(`tasks.${action}`)} disabled={tasks.busy !== ''} onSelect={() => void tasks.press('optimize', action)} />}
        <ListSelectRow tone="accent" label={t('optimize.recheck')} disabled={checking || busy} onSelect={() => void recheck()} />
      </GroupedSection>
      {data?.preview && (
        <Notice tone="accent" className={styles.notice}>
          {t('optimize.suggest.preview')}
        </Notice>
      )}
      {data && files.length > 0 && (
        <>
          <div className={styles.total} data-testid="optimize-suggest-summary">
            <p className={styles.totalSaving}>{t('optimize.suggest.total', { saved: formatSize(Math.max(data.bytes - data.estBytes, 0)) })}</p>
            <p className={styles.totalLine}>{t('optimize.suggest.summary', { count: files.length, size: formatSize(data.bytes), est: formatSize(data.estBytes) })}</p>
          </div>
          <div className={styles.bar} role="toolbar" aria-label={t('optimize.suggest.title')}>
            <Checkbox label={t('optimize.suggest.selectAll', { count: files.length })} checked={allPicked} indeterminate={picked.size > 0 && !allPicked} onChange={pickAll} disabled={busy} />
            <span className={styles.picked} data-testid="optimize-suggest-picked">
              {picked.size > 0 ? t('optimize.suggest.picked', { count: picked.size, saved: formatSize(pickedSaving) }) : ''}
            </span>
            <div className={styles.barActions}>
              <Button size="small" variant="primary" icon="collapse" loading={busy} disabled={picked.size === 0 || busy} onClick={() => void queue()}>
                {t('optimize.selectedBar', { count: picked.size })}
              </Button>
            </div>
          </div>
          <GroupedSection>
            {files.slice(0, shown).map((f) => (
              <ListRow
                key={f.fileId}
                label={fileTitle(f)}
                hint={t('optimize.history.sizesEst', { before: formatSize(f.size), after: formatSize(f.estBytes) })}
                value={f.size > 0 ? t('optimize.history.saved', { percent: t('optimize.percent', { n: Math.round((savingOf(f) / f.size) * 100) }) }) : undefined}
                leading={<Checkbox aria-label={t('optimize.selected', { title: fileTitle(f) })} checked={picked.has(f.fileId)} onChange={(on) => pick(f.fileId, on)} disabled={busy} />}
              />
            ))}
          </GroupedSection>
          {files.length > shown && (
            <div className={styles.more}>
              <Button size="small" variant="secondary" onClick={() => setShown((n) => n + SUGGEST_PAGE)}>
                {t('optimize.history.more')}
              </Button>
            </div>
          )}
        </>
      )}
      {open && (
        <OptimizeSkipped
          group={open}
          hint={groupHint(open, t)}
          onClose={() => setOpen(null)}
          onChanged={() => {
            setQueueTick((n) => n + 1)
            void load()
          }}
          videoParams={data?.preview ? data.videoParams : undefined}
        />
      )}
    </section>
  )
}
