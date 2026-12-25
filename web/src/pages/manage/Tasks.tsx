// «Настройки → Обработка медиатеки» (admin): everything that works on the
// files, in one place, as iOS Settings lists things: a row is a name and, only
// when it matters now, a word at the trailing edge («Идёт», «Осталось 3»,
// «В 01:00», a problem in the warning tone). A row opens its page, where the
// counts, the last run and «Запустить сейчас» are: the compression's
// (/manage/processing/compression), the voice-overs' (VocleanQueue.tsx), the
// others' (TaskPage.tsx). From /api/admin/tasks, updated while the page is open.
//
// Over them, «Сейчас»: every piece of work going on at this moment, each a
// row with its kind's tile, its title, one short line (what is left, why it
// stands, for whom a play is), a bar of how far it is and the percent. Read
// every RUNNING_POLL_MS while something runs, TASKS_POLL_MS otherwise.
import { useEffect, useRef, useState } from 'react'
import { APP_NAME } from '../../brand'
import { errorText, getTasks } from '../../api/client'
import { returnTask, runTaskNow, type TaskQueue } from '../../api/heavy'
import type { LibraryStatus, RunningJob, TaskProgress, TasksView, VocleanStatus } from '../../api/types'
import { formatPercent, locale, t as tr, useT, type Key } from '../../i18n'
import { humanMinutes } from '../../player/timeline'
import { usePolling } from '../../state/usePolling'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow, type RowProgress } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { SettingsIcon, type SettingsGlyph, type SettingsTint } from '../../ui/SettingsIcon'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'

/** How often the progress is read again while the page is open. */
export const TASKS_POLL_MS = 5000
/** How often while something runs now: its bar moves. */
export const RUNNING_POLL_MS = 2000
/** How soon after «Run Now» it is read once more: the read right after the press comes before the task has its turn. */
export const RUN_NOW_REREAD_MS = 1000

type T = ReturnType<typeof useT>

/** Where the compression's page is: the suggestions, the queue and the history. */
export const COMPRESSION_PATH = '/manage/processing/compression'
/** Where the cleaned voice-overs' page is: what is being cleaned and what waits. */
export const VOCLEAN_QUEUE_PATH = '/manage/processing/voclean'

/** A task's page. */
export const taskPath = (id: string) => (id === 'optimize' ? COMPRESSION_PATH : id === 'voclean' ? VOCLEAN_QUEUE_PATH : `/manage/processing/task/${id}`)

/** A worker's name, tile and the settings screen it is set up on ('' none). */
export const WORKERS: Record<string, { label: Key; glyph: SettingsGlyph; tint: SettingsTint; to: string }> = {
  trickplay: { label: 'tasks.trickplay', glyph: 'eye', tint: 'teal', to: '/manage/settings/processing' },
  segments: { label: 'tasks.segments', glyph: 'playRect', tint: 'red', to: '' },
  loudness: { label: 'tasks.loudness', glyph: 'note', tint: 'pink', to: '' },
  optimize: { label: 'tasks.optimize', glyph: 'collapse', tint: 'green', to: '' },
  transcripts: { label: 'tasks.transcripts', glyph: 'captions', tint: 'orange', to: '/manage/settings/ai' },
  vofit: { label: 'tasks.vofit', glyph: 'waveform', tint: 'purple', to: '' },
  scan: { label: 'tasks.scan', glyph: 'stack', tint: 'indigo', to: '/manage/settings/library' },
}

/** A kind of work of «Сейчас»: its name and tile (an unknown kind: its id on a grey tile). */
const RUN_KINDS: Record<string, { label: Key; glyph: SettingsGlyph; tint: SettingsTint }> = {
  playback: { label: 'tasks.now.playback', glyph: 'playRect', tint: 'red' },
  deviceCopy: { label: 'tasks.now.deviceCopy', glyph: 'phoneDown', tint: 'blue' },
  download: { label: 'tasks.now.download', glyph: 'arrowDownCircle', tint: 'teal' },
  optimize: { label: 'tasks.optimize', glyph: 'collapse', tint: 'green' },
  scan: { label: 'tasks.scan', glyph: 'stack', tint: 'indigo' },
  voclean: { label: 'settings.voclean.group', glyph: 'speaker', tint: 'purple' },
  addon: { label: 'tasks.now.addon', glyph: 'puzzle', tint: 'green' },
  import: { label: 'manage.section.import', glyph: 'trayDown', tint: 'green' },
  migrate: { label: 'manage.section.migrate', glyph: 'box', tint: 'orange' },
}

const kindOf = (kind: string) => RUN_KINDS[kind] ?? (WORKERS[kind] ? { label: WORKERS[kind].label, glyph: WORKERS[kind].glyph, tint: WORKERS[kind].tint } : undefined)

/** A running row's title: what it works on (an episode with its season and number), or its kind. */
export function runningTitle(j: RunningJob, t: T): string {
  const kind = kindOf(j.kind)
  const name = j.title || (kind ? t(kind.label) : j.kind)
  return j.season || j.episode ? `${name} · ${t('tasks.now.episode', { season: j.season ?? 0, episode: j.episode ?? 0 })}` : name
}

/** Whom it is for: the profile and the device («Анна, iPhone»). */
const whom = (j: RunningJob) => [j.user, j.device].filter(Boolean).join(', ')

/** What is left of it: «осталось ≈12 мин». */
export const left = (j: RunningJob, t: T) => (j.etaSec && j.etaSec > 0 ? t('tasks.now.eta', { time: humanMinutes(Math.max(1, j.etaSec / 60)) }) : '')

/** «0,8×»: how many seconds of the film an encode makes in a second. */
const speedText = (speed: number) => `${speed.toLocaleString(locale(), { maximumFractionDigits: 1 })}×`

/** A play's transcode is slower than the film: the viewer waits. */
export const tooSlow = (j: RunningJob) => j.kind === 'playback' && !j.state && !!j.speed && j.speed < 0.95

/** A running row's one line: why it stands, else whom a play is for, else what is left, else what the work is. */
export function runningLine(j: RunningJob, t: T): string {
  const kind = kindOf(j.kind)
  const line =
    j.kind === 'playback'
      ? [whom(j), j.mode === 'transcode' ? [t('tasks.now.transcode'), j.speed ? speedText(j.speed) : ''].filter(Boolean).join(' ') : ''].filter(Boolean).join(' · ')
      : (j.state && t(`tasks.now.state.${j.state}` as Key)) || left(j, t) || (j.kind === 'addon' && j.subtitle) || (j.title && kind ? t(kind.label) : '')
  return line.charAt(0).toLocaleUpperCase(locale()) + line.slice(1)
}

/** A running row's bar: a play's is where the viewer is, the rest how much is done; none while it waits or when not known. */
export function runningBar(j: RunningJob, title: string, t: T): RowProgress | undefined {
  if (j.percent === undefined || j.state === 'queued') return undefined
  const watched = j.kind === 'playback'
  return {
    value: j.percent / 100,
    label: t(watched ? 'tasks.now.watched' : 'tasks.now.progressOf', { name: title }),
    tone: watched ? 'label' : j.state ? 'paused' : 'accent',
  }
}

/** A short word at a row's trailing edge; a problem has the warning tone. */
export interface TaskValue {
  text: string
  tone?: 'warning'
}

/** What a heavy task waits for in the queue («В 01:00»); '' when it has no job there. */
export function queueText(q: TaskQueue | undefined, t: T): string {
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

/** What a worker's row says: a problem, what it does or waits for; nothing when all is done. */
export function workerValue(p: TaskProgress, t: T): TaskValue {
  if (p.state && p.state !== 'off') return { text: t(`tasks.state.${p.state}`), tone: 'warning' }
  if (p.state === 'off') return { text: t('tasks.state.off') }
  if (p.error) return { text: t('tasks.problem'), tone: 'warning' }
  return { text: queueText(p.queue, t) || (p.running ? t('tasks.running') : '') }
}

/** The scan's: running, waiting or failed. */
export function scanValue(s: LibraryStatus, t: T): TaskValue {
  if (s.running) return { text: t('tasks.running') }
  if (s.queued) return { text: t('tasks.queue.queued') }
  return s.error ? { text: t('tasks.problem'), tone: 'warning' } : { text: '' }
}

/** The cleaned voice-overs': how many are left. */
export const vocleanValue = (v: VocleanStatus, t: T): TaskValue => ({ text: v.queued > 0 ? t('tasks.left', { count: v.queued.toLocaleString(locale()) }) : '' })

/** The button a heavy task's row has: back to the schedule when hurried, «Запустить сейчас» while it waits, else none. */
export function queueAction(q: TaskQueue | undefined): 'return' | 'runNow' | null {
  if (q?.urgent) return 'return'
  return q?.state === 'queued' || q?.state === 'window' || q?.state === 'playback' ? 'runNow' : null
}

/** «Сейчас»: a row for each piece of work going on. */
function RunningGroup({ running }: { running: RunningJob[] }) {
  const t = useT()
  return (
    <GroupedSection title={t('tasks.now.title')} id="tasks-now">
      {running.length === 0 ? (
        <ListRow label={<span className={m.nowEmpty}>{t('tasks.now.none')}</span>} />
      ) : (
        running.map((j) => {
          const kind = kindOf(j.kind)
          const title = runningTitle(j, t)
          const line = runningLine(j, t)
          const slow = tooSlow(j)
          const value = j.percent !== undefined && j.kind !== 'playback' && j.state !== 'queued' ? formatPercent(Math.floor(j.percent)) : slow ? t('tasks.now.slow') : ''
          const bar = runningBar(j, title, t)
          const glyph = kind?.glyph ?? 'sliders'
          const tint = kind?.tint ?? 'gray'
          return j.link ? (
            <ListLinkRow key={j.id} to={j.link} icon={glyph} tint={tint} label={title} hint={line} value={value} valueTone={slow ? 'warning' : undefined} progress={bar} clamp />
          ) : (
            <ListRow key={j.id} leading={<SettingsIcon glyph={glyph} tint={tint} />} label={title} hint={line} value={value} progress={bar} clamp />
          )
        })
      )}
    </GroupedSection>
  )
}

/** /api/admin/tasks read again and again, and a heavy task's «Запустить сейчас» / «Вернуть в расписание». */
export function useTasks() {
  const t = useT()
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
    (view?.running?.length ?? 0) > 0 ? RUNNING_POLL_MS : TASKS_POLL_MS,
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
  return { view, error, problem, busy, press }
}

/** A heavy task's state in the queue and its button, on the task's own page; nothing while it has nothing to wait for. */
export function TaskRunRows({ id, tasks, said }: { id: string; tasks: ReturnType<typeof useTasks>; /** the page already says its state: a problem */ said?: boolean }) {
  const t = useT()
  const { view, busy, press } = tasks
  const queue = id === 'voclean' ? view?.vocleanQueue : view?.workers?.find((w) => w.id === id)?.queue
  const action = queueAction(queue)
  if (!action) return null
  // hurried and between two jobs it waits for nothing: the button alone
  const waiting = queueText(queue, t)
  return (
    <>
      {waiting && !said && <ListRow label={t('tasks.status')} value={waiting} />}
      <ListSelectRow tone="accent" label={t(`tasks.${action}`)} disabled={busy !== ''} onSelect={() => void press(id, action)} />
    </>
  )
}

/** The same as a group of its own, for a page with other groups (the compression's, the voice-overs'). */
export function TaskRunGroup({ id }: { id: string }) {
  const tasks = useTasks()
  const queue = id === 'voclean' ? tasks.view?.vocleanQueue : tasks.view?.workers?.find((w) => w.id === id)?.queue
  return (
    <>
      {tasks.problem && <Notice tone="destructive">{tasks.problem}</Notice>}
      {queueAction(queue) && (
        <GroupedSection>
          <TaskRunRows id={id} tasks={tasks} />
        </GroupedSection>
      )}
    </>
  )
}

export function Tasks() {
  const t = useT()
  const { view, error } = useTasks()
  useEffect(() => {
    document.title = `${tr('manage.section.processing')} — ${APP_NAME}`
  }, [])

  const row = (id: string, value: TaskValue) => {
    const known = WORKERS[id]
    return <ListLinkRow key={id} icon={known?.glyph ?? 'sliders'} tint={known?.tint ?? 'gray'} label={known ? t(known.label) : id} value={value.text} valueTone={value.tone} to={taskPath(id)} />
  }

  return (
    <section aria-labelledby="tasks-title">
      <header className={m.header}>
        <h2 id="tasks-title" className={m.title}>
          {t('manage.section.processing')}
        </h2>
      </header>
      {error && <Notice tone="destructive">{error}</Notice>}
      {!view && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('tasks.loading')}
        </div>
      )}
      {view && <RunningGroup running={view.running ?? []} />}
      {view && (
        <GroupedSection title={t('manage.section.tasks')}>
          {view.scan && row('scan', scanValue(view.scan, t))}
          {view.voclean && <ListLinkRow icon="speaker" tint="purple" label={t('settings.voclean.group')} value={vocleanValue(view.voclean, t).text} to={VOCLEAN_QUEUE_PATH} />}
          {view.workers.map((w) => row(w.id, workerValue(w, t)))}
          {/* a server that does not report the compression's worker still has its page */}
          {!view.workers.some((w) => w.id === 'optimize') && row('optimize', { text: '' })}
        </GroupedSection>
      )}
      {view && (
        <GroupedSection>
          <ListLinkRow icon="cpu" tint="gray" label={t('tasks.settings')} to="/manage/settings/processing" />
        </GroupedSection>
      )}
    </section>
  )
}
