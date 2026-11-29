// «Управление → Задачи» (admin): what the server does in the background, in
// one place — the library scan, the cleaned voice-overs, the scrub preview
// frames, the search for intros and credits, the loudness of the music, the
// audiobooks' transcripts, the compression, the fit of found voice-overs —
// each with how much is done, whether it runs now (or what it waits for) and
// when it last ran. Updated while the page is open. A heavy task waiting in
// the queue has «Запустить сейчас», one hurried that way «Вернуть в
// расписание». The settings of each stay where they belong (a row opens
// them: «Медиатека», «Обработка»). Progress comes from /api/admin/tasks.
import { useEffect, useId, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { APP_NAME } from '../../brand'
import { errorText, getTasks } from '../../api/client'
import { returnTask, runTaskNow, type TaskQueue } from '../../api/heavy'
import type { LibraryStatus, TaskProgress, TasksView, VocleanStatus } from '../../api/types'
import { formatPercent, locale, t as tr, useT, type Key } from '../../i18n'
import { ago } from '../../state/format'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { GroupedSection, ListLinkRow, ListRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { SettingsIcon, type SettingsGlyph, type SettingsTint } from '../../ui/SettingsIcon'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'

/** How often the progress is read again while the page is open. */
export const TASKS_POLL_MS = 5000
/** How soon after «Run Now» it is read once more: the read right after the press comes before the task has its turn. */
export const RUN_NOW_REREAD_MS = 1000

type T = ReturnType<typeof useT>

/** A worker's name, tile and the settings screen it is set up on ('' none). */
const WORKERS: Record<string, { label: Key; glyph: SettingsGlyph; tint: SettingsTint; to: string }> = {
  trickplay: { label: 'tasks.trickplay', glyph: 'eye', tint: 'teal', to: '/manage/settings/processing' },
  segments: { label: 'tasks.segments', glyph: 'playRect', tint: 'red', to: '/manage/settings/processing' },
  loudness: { label: 'tasks.loudness', glyph: 'note', tint: 'pink', to: '' },
  optimize: { label: 'tasks.optimize', glyph: 'box', tint: 'green', to: '/manage/optimize' },
  transcripts: { label: 'tasks.transcripts', glyph: 'captions', tint: 'orange', to: '/manage/settings/ai' },
  vofit: { label: 'tasks.vofit', glyph: 'waveform', tint: 'purple', to: '' },
}

const percent = (done: number, total: number) => (total > 0 ? formatPercent(Math.floor((done / total) * 100)) : '')

/** What a heavy task does in the queue («ждёт окна, начнёт в 01:00»); '' when it has no job there. */
function queueText(q: TaskQueue | undefined, t: T): string {
  switch (q?.state) {
    case 'running':
      return t('tasks.running')
    case 'queued':
      return t('tasks.queue.queued')
    case 'playback':
      return t('tasks.queue.playback')
    case 'window':
      if (!q.startsAt) return t('tasks.queue.windowAny')
      if (q.startsDay === undefined) return t('tasks.queue.window', { at: q.startsAt })
      return t('tasks.queue.windowDay', { day: t(`tasks.day.${q.startsDay}` as Key), at: q.startsAt })
    default:
      return ''
  }
}

/** A worker's line: «Готово 120 из 3400 · идёт сейчас», with what it is on and what failed.
 * What the queue says of it stands in place of the worker's own state. */
export function workerLine(p: TaskProgress, t: T): string {
  const parts: string[] = []
  if (p.total > 0) parts.push(t('tasks.done', { done: p.done, total: p.total }))
  else if (p.lastRun) parts.push(t('tasks.nothing'))
  const queued = queueText(p.queue, t)
  if (queued) parts.push(queued)
  else if (p.state) parts.push(t(`tasks.state.${p.state}`))
  else if (p.running) parts.push(t('tasks.running'))
  if (p.now) parts.push(t('tasks.now', { name: p.now, percent: formatPercent(p.nowPercent ?? 0) }))
  if (!p.running && p.lastRun) parts.push(t('tasks.lastRun', { ago: ago(p.lastRun) }))
  if (parts.length === 0) parts.push(t('tasks.notYet'))
  if (p.error) parts.push(t('tasks.error', { error: p.error }))
  const line = parts.join(' · ')
  return line.charAt(0).toLocaleUpperCase(locale()) + line.slice(1)
}

/** The scan's line: running, waiting, or the last one's counts and when. */
export function scanLine(s: LibraryStatus, t: T): string {
  if (s.running) return t('tasks.scan.running')
  if (s.queued) return t('tasks.scan.queued')
  if (s.error) return t('tasks.scan.failed', { error: s.error })
  if (!s.finishedAt) return t('tasks.notYet')
  const counts = [t('settings.rescan.movies', { count: s.movies }), t('settings.rescan.episodes', { count: s.episodes })]
  if (s.albums) counts.push(t('settings.rescan.albums', { count: s.albums }))
  if (s.books) counts.push(t('settings.rescan.books', { count: s.books }))
  return t('tasks.scan.last', { ago: ago(s.finishedAt), list: counts.join(', ') })
}

/** The cleaned voice-overs' line (their own counts: done, queued, failed, not eligible). */
export function vocleanLine(v: VocleanStatus, t: T, queue?: TaskQueue): string {
  const counts = t('settings.voclean.counts', { done: v.done, queued: v.queued, failed: v.failed, notEligible: v.notEligible })
  return [counts, v.backfill ? t('tasks.voclean.backfill') : '', queueText(queue, t)].filter(Boolean).join(' · ')
}

/** The button a heavy task's row has: back to the schedule when hurried, «Запустить сейчас» while it waits, else none. */
function queueAction(q: TaskQueue | undefined): 'return' | 'runNow' | null {
  if (q?.urgent) return 'return'
  return q?.state === 'queued' || q?.state === 'window' || q?.state === 'playback' ? 'runNow' : null
}

export function Tasks() {
  const t = useT()
  const navigate = useNavigate()
  const [view, setView] = useState<TasksView | null>(null)
  const [error, setError] = useState('')
  // why the last press did nothing; it stays until the next press (a read that works is no reason to hide it)
  const [problem, setProblem] = useState('')
  // the task whose button was pressed: busy until the read that follows the press
  const [busy, setBusy] = useState('')
  const answered = useRef(false)
  // a press starts the polling over, so that its effect is read at once and a read already out is dropped
  const [presses, setPresses] = useState(0)
  // how many times «Run Now» went through: each is followed by one more read
  const [hurried, setHurried] = useState(0)
  const ids = useId()

  useEffect(() => {
    document.title = `${tr('manage.section.tasks')} — ${APP_NAME}`
  }, [])
  const free = () => {
    if (!answered.current) return
    answered.current = false
    setBusy('')
  }
  usePolling(
    (signal) =>
      getTasks(signal).then(
        (v) => {
          if (signal.aborted) return
          setView(v)
          setError('')
          free()
        },
        (e: unknown) => {
          if (signal.aborted) return
          setError(errorText(e, tr('tasks.loadFailed')))
          free()
        },
      ),
    TASKS_POLL_MS,
    { key: presses },
  )

  useEffect(() => {
    if (!hurried) return
    const later = window.setTimeout(() => setPresses((n) => n + 1), RUN_NOW_REREAD_MS)
    return () => window.clearTimeout(later)
  }, [hurried])

  const press = async (id: string, action: 'return' | 'runNow') => {
    setBusy(id)
    setProblem('')
    try {
      await (action === 'return' ? returnTask(id) : runTaskNow(id))
      if (action === 'runNow') setHurried((n) => n + 1)
    } catch (e) {
      setProblem(errorText(e, t('tasks.actionFailed')))
    }
    answered.current = true
    setPresses((n) => n + 1)
  }

  const row = (key: string, label: string, glyph: SettingsGlyph, tint: SettingsTint, line: string, value: string, to: string, queue?: TaskQueue) => {
    const action = queueAction(queue)
    if (action) {
      const labelId = `${ids}-${key}`
      return (
        <ListRow
          key={key}
          id={labelId}
          leading={<SettingsIcon glyph={glyph} tint={tint} />}
          label={label}
          hint={line}
          value={value}
          disclosure={to ? { label: t('tasks.open', { name: label }), onOpen: () => navigate(to) } : null}
        >
          <Button size="small" variant="secondary" loading={busy === key} disabled={busy !== ''} aria-describedby={labelId} onClick={() => void press(key, action)}>
            {t(`tasks.${action}`)}
          </Button>
        </ListRow>
      )
    }
    return to ? (
      <ListLinkRow key={key} icon={glyph} tint={tint} label={label} hint={line} value={value} onOpen={() => navigate(to)} />
    ) : (
      <ListRow key={key} leading={<SettingsIcon glyph={glyph} tint={tint} />} label={label} hint={line}>
        {value && <span className={m.rowHint}>{value}</span>}
      </ListRow>
    )
  }

  return (
    <section aria-labelledby="tasks-title">
      <header className={m.header}>
        <h2 id="tasks-title" className={m.title}>
          {t('manage.section.tasks')}
        </h2>
      </header>
      {error && <Notice tone="destructive">{error}</Notice>}
      {problem && <Notice tone="destructive">{problem}</Notice>}
      {!view && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('tasks.loading')}
        </div>
      )}
      {view && (
        <GroupedSection footer={t('tasks.footer')}>
          {view.scan && row('scan', t('tasks.scan'), 'stack', 'indigo', scanLine(view.scan, t), '', '/manage/settings/library')}
          {view.voclean &&
            row(
              'voclean',
              t('settings.voclean.group'),
              'speaker',
              'purple',
              vocleanLine(view.voclean, t, view.vocleanQueue),
              percent(view.voclean.done, view.voclean.done + view.voclean.queued),
              '/manage/settings/processing',
              view.vocleanQueue,
            )}
          {view.workers.map((w) => {
            const known = WORKERS[w.id]
            return row(w.id, known ? t(known.label) : w.id, known?.glyph ?? 'sliders', known?.tint ?? 'gray', workerLine(w, t), percent(w.done, w.total), known?.to ?? '', w.queue)
          })}
        </GroupedSection>
      )}
    </section>
  )
}
