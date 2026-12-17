// «Обработка медиатеки → Сжатие»: the library files the optimizer's
// rules would take now (the server's own judgement, from the stored media
// info: nothing is probed here), the biggest saving first, with what each is
// and what it would become. The total at the top; a file, a few or all are
// picked and queued as a hand pick (when they are compressed is the heavy
// tasks' queue: its shared window, and «Run Now» there). Under the list: how
// many files are left out and why, in a few groups; a group opens the files in
// it, each with its reason (OptimizeSkipped). Over the list, «В очереди»: the
// jobs queued or running, as a transfer list with the running one's progress
// (OptimizeQueue). At the very top, «Сжатие сэкономило …»: what compression
// has given back, per disk (components/optimize/SavingsCard.tsx). With the
// video rule off nothing is taken by itself, so the list says it is an offer
// (what re-encoding to HEVC would give) and the queue names that choice.
// Under the card the ways to the settings and the history, and «Проверить
// снова»: the suggestions are worked out again from the files as they are on
// the disk now, and the line under the group says when and what came of it.
// Its own endpoint (/api/admin/optimize/suggestions).
import { useCallback, useEffect, useMemo, useState } from 'react'
import { APP_NAME } from '../../brand'
import { errorText } from '../../api/client'
import { enqueueOptimize, getOptimizeSuggestions, type OptimizeSuggestion, type OptimizeSuggestions as Suggestions } from '../../api/optimize'
import { Icon } from '../../components/Icon'
import { fileTitle, suggestionLine } from '../../components/optimize/fileText'
import { reasonText, skipGroups, type SkipGroup } from '../../components/optimize/format'
import { SavingsCard } from '../../components/optimize/SavingsCard'
import { locale, useT, type Key } from '../../i18n'
import { formatSize } from '../../state/format'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../../ui/List'
import { EmptyState } from '../../ui/EmptyState'
import { Notice } from '../../ui/Notice'
import { Spinner } from '../../ui/Spinner'
import { SettingsBackLink } from './Manage'
import m from './Manage.module.css'
import { OptimizeQueue } from './OptimizeQueue'
import { OptimizeSkipped } from './OptimizeSkipped'
import styles from './OptimizeSuggestions.module.css'

/** How many rows show before «Показать ещё» (a library is thousands of files). */
export const SUGGEST_PAGE = 100
/** Where «Обработка медиатеки» is: the way back. */
export const PROCESSING_PATH = '/manage/processing'
/** Where the history is. */
export const HISTORY_PATH = '/manage/processing/compression/history'

type T = ReturnType<typeof useT>

/** The words under a group of the files that are left out: what it means and what can be done; «Прочее» names its reasons. */
export function groupHint(g: SkipGroup, minSaving: number, t: T): string {
  if (g.id === 'other') return g.codes.map(([code, n]) => `${reasonText(code, t)} — ${n}`).join(', ')
  return t(`optimize.suggest.group.${g.id}.hint` as Key, { n: minSaving })
}

/** A time of day as the clock shows it: «19:20». */
const clockTime = (d: Date) => d.toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' })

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
  // «Проверить снова»: running, and when the last one ended with how many it offers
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
  const groups = data ? skipGroups(data.skipped) : []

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
  return (
    <section aria-labelledby="optimize-suggest-title">
      <SettingsBackLink to={PROCESSING_PATH} label={t('manage.section.processing')} />
      <header className={m.header}>
        <h2 id="optimize-suggest-title" className={m.title}>
          {t('optimize.page.title')}
        </h2>
      </header>
      <SavingsCard refreshKey={queueTick} />
      {/* the ways to the settings and the history, and «Проверить снова»: rows
          of a group, as iOS Settings has them, not capsules over the page */}
      <GroupedSection
        className={styles.links}
        footer={
          checking ? t('optimize.recheck.running') : checked ? t(checked.count > 0 ? 'optimize.recheck.found' : 'optimize.recheck.none', { time: clockTime(checked.at), count: checked.count }) : undefined
        }
      >
        <ListLinkRow icon="cpu" tint="gray" label={t('optimize.suggest.settings')} to="/manage/settings/processing" />
        <ListLinkRow icon="updates" tint="orange" label={t('optimize.history')} to={HISTORY_PATH} />
        <ListSelectRow tone="accent" label={t('optimize.recheck')} disabled={checking || busy} onSelect={() => void recheck()} />
      </GroupedSection>
      {(error || problem) && (
        <Notice tone="destructive" className={styles.notice} actions={error ? <Button size="small" variant="secondary" onClick={() => void load()}>{t('optimize.history.retry')}</Button> : undefined}>
          {problem || error}
        </Notice>
      )}
      {done && (
        <p className={`${m.groupFoot} ${m.ok} ${m.footGap}`} role="status">
          {done}
        </p>
      )}
      {!data && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('optimize.suggest.loading')}
        </div>
      )}
      <OptimizeQueue refreshKey={queueTick} onChanged={() => void load()} />
      {data?.preview && (
        <Notice tone="accent" className={styles.notice}>
          {t('optimize.suggest.preview')}
        </Notice>
      )}
      {data && !data.musicRule && (
        <p className={`${m.groupFoot} ${m.footGap}`} data-testid="optimize-suggest-music-off">
          {t('optimize.suggest.musicOff')}
        </p>
      )}
      {data && files.length === 0 && (
        <EmptyState as="h3" icon={<Icon name="collapse" size={40} strokeWidth={1.4} />} title={t('optimize.suggest.empty')} hint={t('optimize.suggest.emptyHint')} />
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
                hint={suggestionLine(f, t)}
                stack
                leading={<Checkbox aria-label={t('optimize.selected', { title: fileTitle(f) })} checked={picked.has(f.fileId)} onChange={(on) => pick(f.fileId, on)} disabled={busy} />}
              >
                <div className={styles.nums}>
                  <span className={styles.after}>{t('optimize.history.sizesEst', { before: formatSize(f.size), after: formatSize(f.estBytes) })}</span>
                  <span className={styles.saving}>{t('optimize.suggest.saving', { size: formatSize(savingOf(f)), percent: f.size > 0 ? Math.round((savingOf(f) / f.size) * 100) : 0 })}</span>
                </div>
              </ListRow>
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
      {data && groups.length > 0 && (
        <GroupedSection title={t('optimize.suggest.left')} className={styles.sectionGap}>
          {groups.map((g) => (
            <ListLinkRow
              key={g.id}
              label={t(`optimize.suggest.group.${g.id}` as Key)}
              hint={groupHint(g, data.minSavingPct, t)}
              value={<span data-testid={`optimize-suggest-left-${g.id}`}>{g.count.toLocaleString(locale())}</span>}
              onOpen={() => setOpen(g)}
            />
          ))}
        </GroupedSection>
      )}
      {open && (
        <OptimizeSkipped
          group={open}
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
