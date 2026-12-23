// The files of one group of «Не предлагается», in a sheet: each as a card like
// the suggestions' — its name and its size, and the reason it is left out only
// when the list holds several (the server says it per file: the same judgement
// the counts come from). The biggest first, the server's cap says
// how many it sends; «Показать ещё» shows them a hundred at a time.
//
// Some files can be acted on, and stand first under a name of their own:
//   release — an addon keeps the file (a download's copy hard-linked into the
//             library): «Отпустить» asks it to let go (the download leaves its
//             list, the file stays in the library), then queues the file;
//   force   — a hand pick takes it all the same (tried before, or saving less
//             than the threshold): «Сжать принудительно» queues it.
// At rest the section's name carries the action on all of them («Отпустить
// все»); «Выбрать» enters select mode: the rows get boxes, the bar over them
// picks all and «Готово» leaves, the sheet's button acts on the picked ones.
// Each asks first, in words that say what will happen.
import { useEffect, useMemo, useState } from 'react'
import { errorText } from '../../api/client'
import { enqueueOptimize, getOptimizeSkipped, releaseOptimize, type OptimizeParams, type OptimizeReleaseRefused, type OptimizeSkippedFile, type OptimizeSkippedList } from '../../api/optimize'
import { fileTitle, skippedWhy } from '../../components/optimize/fileText'
import { reasonText, type SkipGroup } from '../../components/optimize/format'
import { useT, type Key } from '../../i18n'
import { formatSize } from '../../state/format'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { GroupedSection, ListRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { SelectionBar } from '../../ui/SelectionBar'
import { Sheet, type SheetAction } from '../../ui/Sheet'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'
import styles from './OptimizeSuggestions.module.css'

/** How many rows show before «Показать ещё». */
export const SKIPPED_PAGE = 100

/** The files that were not let go by why, the reason with the most files first: a hundred files are held by a few downloads. */
export function refusedByReason(refused: OptimizeReleaseRefused[], why: (r: OptimizeReleaseRefused) => string): { why: string; files: OptimizeReleaseRefused[] }[] {
  const by = new Map<string, OptimizeReleaseRefused[]>()
  for (const r of refused) {
    const w = why(r)
    by.set(w, [...(by.get(w) ?? []), r])
  }
  return [...by].map(([w, files]) => ({ why: w, files })).sort((a, b) => b.files.length - a.files.length)
}

type Action = 'release' | 'force'

/** What can be done with the group's files: release when an addon keeps some that can be asked, force when a hand pick takes some. */
export function groupAction(files: OptimizeSkippedFile[]): Action | null {
  if (files.some((f) => f.releasable)) return 'release'
  if (files.some((f) => f.forcible)) return 'force'
  return null
}

const actsOn = (a: Action | null, f: OptimizeSkippedFile) => (a === 'release' ? !!f.releasable : a === 'force' ? !!f.forcible : false)

export interface OptimizeSkippedProps {
  group: SkipGroup
  /** Why the group is left out, when its name does not say it. */
  hint?: string
  onClose: () => void
  /** Something was queued or let go: the page reads its lists again. */
  onChanged?: () => void
  /** The choice a video is queued with when the video rule is off (the suggestions' offer); none: the settings'. */
  videoParams?: OptimizeParams
}

export function OptimizeSkipped({ group, hint, onClose, onChanged, videoParams }: OptimizeSkippedProps) {
  const t = useT()
  const [list, setList] = useState<OptimizeSkippedList | null>(null)
  const [error, setError] = useState('')
  const [shown, setShown] = useState(SKIPPED_PAGE)
  const [attempt, setAttempt] = useState(0)
  const [picking, setPicking] = useState(false)
  const [picked, setPicked] = useState<Set<number>>(new Set())
  // what the confirmation is about: the picked files, or every one the action takes
  const [confirm, setConfirm] = useState<'picked' | 'all' | null>(null)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const [done, setDone] = useState('')
  const [refused, setRefused] = useState<OptimizeReleaseRefused[]>([])
  const codes = group.codes.map(([code]) => code).join(',')
  const mixed = group.id === 'tried' || group.codes.length > 1

  useEffect(() => {
    const ac = new AbortController()
    setError('')
    getOptimizeSkipped(codes.split(','), undefined, ac.signal).then(
      (l) => {
        setList(l)
        // what left the list is no longer picked
        setPicked((p) => new Set([...p].filter((id) => l.files.some((f) => f.fileId === id))))
      },
      (e: unknown) => !ac.signal.aborted && setError(errorText(e, t('optimize.skipped.loadFailed'))),
    )
    return () => ac.abort()
  }, [codes, attempt, t])

  const files = useMemo(() => list?.files ?? [], [list])
  const action = groupAction(files)
  const acting = useMemo(() => files.filter((f) => actsOn(action, f)), [files, action])
  const rest = useMemo(() => files.filter((f) => !actsOn(action, f)), [files, action])
  const byId = useMemo(() => new Map(files.map((f) => [f.fileId, f])), [files])
  const targets = confirm === 'all' ? acting : acting.filter((f) => picked.has(f.fileId))

  const pick = (id: number, on: boolean) =>
    setPicked((p) => {
      const next = new Set(p)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })

  const run = async () => {
    if (!action || targets.length === 0) return
    setBusy(true)
    setProblem('')
    setDone('')
    setRefused([])
    const ids = targets.map((f) => f.fileId)
    // with the video rule off the settings would call the videos "already fine": the offer's own choice goes with them
    const params = videoParams && targets.some((f) => f.kind === 'video') ? videoParams : undefined
    try {
      if (action === 'release') {
        const r = await releaseOptimize(ids, params)
        const parts = []
        if (r.released > 0) parts.push(t('optimize.release.done', { count: r.released }))
        if (r.released > 0 || r.queued > 0) parts.push(t(r.queued > 0 ? 'optimize.queued' : 'optimize.queued.none', { count: r.queued }))
        setDone(parts.join('. '))
        setRefused(r.refused)
      } else {
        const r = await enqueueOptimize({ scope: { fileIds: ids }, params })
        setDone(t(r.queued > 0 ? 'optimize.queued' : 'optimize.queued.none', { count: r.queued }))
      }
      setConfirm(null)
      setPicking(false)
      setPicked(new Set())
      setShown(SKIPPED_PAGE)
      setAttempt((n) => n + 1)
      onChanged?.()
    } catch (e) {
      setConfirm(null)
      setProblem(errorText(e, t('optimize.sheet.failed')))
    } finally {
      setBusy(false)
    }
  }

  const why = (r: OptimizeReleaseRefused) => {
    if (r.code === 'refused' && r.error) return r.error
    if (r.code === 'kept') return t('optimize.release.kept')
    if (r.code === 'failed') return t('optimize.release.failed')
    return reasonText(r.code, t)
  }

  const row = (f: OptimizeSkippedFile, box: boolean) => (
    <ListRow
      key={f.fileId}
      label={fileTitle(f)}
      // the list's name says why, unless it holds several reasons
      hint={mixed && !f.releasable ? skippedWhy(f, t) : undefined}
      leading={box ? <Checkbox aria-label={t('optimize.selected', { title: fileTitle(f) })} checked={picked.has(f.fileId)} onChange={(on) => pick(f.fileId, on)} disabled={busy} /> : undefined}
    >
      {f.size > 0 && <span className={styles.after}>{formatSize(f.size)}</span>}
    </ListRow>
  )

  const actions: SheetAction[] =
    picking && action
      ? [{ label: t(`optimize.${action}.picked`, { count: picked.size }), kind: 'primary', disabled: picked.size === 0 || busy, run: () => setConfirm('picked') }]
      : []
  const shownActing = Math.min(shown, acting.length)
  const shownRest = Math.min(Math.max(shown - acting.length, 0), rest.length)
  const total = list?.total ?? 0
  const capNote = total > Math.min(shown, files.length) ? t('optimize.skipped.shown', { shown: Math.min(shown, files.length), total }) : undefined
  return (
    <>
      <Sheet
        title={t(`optimize.suggest.group.${group.id}` as Key)}
        message={hint || undefined}
        role="dialog"
        size="large"
        dismissOnOutside={!picking}
        busy={busy}
        actions={actions}
        onCancel={onClose}
      >
        {(error || problem) && (
          <Notice tone="destructive" className={styles.notice} actions={error ? <Button size="small" variant="secondary" onClick={() => setAttempt((n) => n + 1)}>{t('optimize.history.retry')}</Button> : undefined}>
            {problem || error}
          </Notice>
        )}
        {done && (
          <p className={`${m.groupFoot} ${m.ok} ${styles.notice}`} role="status">
            {done}
          </p>
        )}
        {refused.length > 0 && (
          <Notice tone="warning" className={styles.notice} title={t('optimize.release.refused', { count: refused.length })}>
            <ul className={styles.refused}>
              {refusedByReason(refused, why).map((g) => {
                const only = g.files.length === 1 ? byId.get(g.files[0]!.fileId) : undefined
                return <li key={g.why}>{only ? t('optimize.release.refusedLine', { title: fileTitle(only), why: g.why }) : t('optimize.release.refusedCount', { count: g.files.length, why: g.why })}</li>
              })}
            </ul>
          </Notice>
        )}
        {!list && !error && (
          <div className={m.spinnerRow} role="status">
            <Spinner track className={m.spinner} /> {t('optimize.skipped.loading')}
          </div>
        )}
        {list && files.length === 0 && <p className={m.groupFoot}>{t('optimize.skipped.empty')}</p>}
        {action && acting.length > 0 && (
          <div className={styles.selectRow}>
            {picking ? (
              <SelectionBar
                label={t('optimize.suggest.selectAll', { count: acting.length })}
                total={acting.length}
                picked={picked.size}
                onAll={(on) => setPicked(on ? new Set(acting.map((f) => f.fileId)) : new Set())}
                doneLabel={t('common.done')}
                onDone={() => {
                  setPicking(false)
                  setPicked(new Set())
                }}
                disabled={busy}
              />
            ) : (
              <Button size="small" variant="secondary" onClick={() => setPicking(true)} disabled={busy}>
                {t('optimize.select')}
              </Button>
            )}
          </div>
        )}
        {action && acting.length > 0 && (
          <GroupedSection
            // picking, the bar over it names the files already
            title={picking ? undefined : t(`optimize.${action}.section`, { count: acting.length })}
            action={
              picking ? undefined : (
                <Button variant="link" onClick={() => setConfirm('all')} disabled={busy}>
                  {t(`optimize.${action}.all`)}
                </Button>
              )
            }
            footer={shownRest === 0 ? capNote : undefined}
          >
            {acting.slice(0, shownActing).map((f) => row(f, picking))}
          </GroupedSection>
        )}
        {shownRest > 0 && (
          <GroupedSection
            title={action && acting.length > 0 ? t('optimize.skipped.rest', { count: rest.length }) : undefined}
            className={action && acting.length > 0 ? styles.sectionGap : undefined}
            footer={capNote}
          >
            {rest.slice(0, shownRest).map((f) => row(f, false))}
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
      {confirm && action && (
        <Sheet
          title={t(`optimize.${action}.confirmTitle`, { count: targets.length })}
          message={t(`optimize.${action}.confirmText`)}
          busy={busy}
          onCancel={() => setConfirm(null)}
          actions={[
            { label: t('common.cancel'), kind: 'cancel', run: () => setConfirm(null) },
            { label: t(`optimize.${action}.confirm`), kind: 'primary', disabled: targets.length === 0, run: () => void run() },
          ]}
        />
      )}
    </>
  )
}
