// «Настройки → Обработка медиатеки» (admin): everything that works on the
// files, in one place — the library scan, the cleaned voice-overs, the scrub
// preview frames, the search for intros and credits, the loudness of the
// music, the audiobooks' transcripts, the compression, the fit of found
// voice-overs — each with how much is done, whether it runs now (or what it
// waits for) and when it last ran. Updated while the page is open. Every row
// is one line of name and two of detail with a thin bar of how much is done
// under them (as «Сейчас» draws its work) and the chevron at the trailing
// edge, as iOS Settings lists them; a heavy task waiting in the queue has a
// round ▶ «Запустить сейчас» before the chevron, one hurried that way a round
// «Вернуть в расписание» — on the row's first line, never on a line of its
// own. The compression row opens the compression's own page
// (suggestions, queue, history: /manage/processing/compression) and the voice-overs' row
// theirs (what is being cleaned, what waits: VocleanQueue.tsx); the others
// open their settings where they belong («Медиатека», «Обработка»), and
// «Настройки обработки» under the list. Progress comes from /api/admin/tasks.
//
// Over them, «Сейчас»: every piece of work going on at this moment, each a
// row with its kind's tile — a play (direct, remuxed or transcoded, on what
// hardware and how fast, for whom on which device, where the viewer is), a
// copy for a device's offline save being made, a download to a device, the
// file being compressed, the scan, a heavy task on its title, an addon's
// download, an import or a migration — its title on one line, the details on
// the next, a bar of how far it is with the percent and what is left at the
// trailing edge. A row opens its page. Read every RUNNING_POLL_MS while
// something runs, TASKS_POLL_MS otherwise.
import { useEffect, useId, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { APP_NAME } from '../../brand'
import { errorText, getTasks } from '../../api/client'
import { returnTask, runTaskNow, type TaskQueue } from '../../api/heavy'
import type { LibraryStatus, RunningJob, TaskProgress, TasksView, VocleanStatus } from '../../api/types'
import { phaseName } from '../../components/optimize/format'
import { formatPercent, locale, t as tr, useT, type Key } from '../../i18n'
import { clock, humanMinutes } from '../../player/timeline'
import { ago, formatRate, formatSize } from '../../state/format'
import { usePolling } from '../../state/usePolling'
import { IconButton } from '../../ui/IconButton'
import { GroupedSection, ListLinkRow, ListRow, type RowProgress } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { SettingsIcon, type SettingsGlyph, type SettingsTint } from '../../ui/SettingsIcon'
import { Spinner } from '../../ui/Spinner'
import { serviceName } from './import/serviceName'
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

/** A worker's name, tile and the settings screen it is set up on ('' none). */
const WORKERS: Record<string, { label: Key; glyph: SettingsGlyph; tint: SettingsTint; to: string }> = {
  trickplay: { label: 'tasks.trickplay', glyph: 'eye', tint: 'teal', to: '/manage/settings/processing' },
  segments: { label: 'tasks.segments', glyph: 'playRect', tint: 'red', to: '/manage/settings/processing' },
  loudness: { label: 'tasks.loudness', glyph: 'note', tint: 'pink', to: '' },
  optimize: { label: 'tasks.optimize', glyph: 'collapse', tint: 'green', to: COMPRESSION_PATH },
  transcripts: { label: 'tasks.transcripts', glyph: 'captions', tint: 'orange', to: '/manage/settings/ai' },
  vofit: { label: 'tasks.vofit', glyph: 'waveform', tint: 'purple', to: '' },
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

/** A transcode's hardware by its mode («процессор» for software). */
const HW_NAMES: Record<string, string> = { qsv: 'Quick Sync', vaapi: 'VA-API', nvenc: 'NVENC', videotoolbox: 'VideoToolbox' }

const kindOf = (kind: string) => RUN_KINDS[kind] ?? (WORKERS[kind] ? { label: WORKERS[kind].label, glyph: WORKERS[kind].glyph, tint: WORKERS[kind].tint } : undefined)

/** A running row's title: what it works on (an episode with its season and number), or its kind. */
export function runningTitle(j: RunningJob, t: T): string {
  const kind = kindOf(j.kind)
  const name = j.title || (kind ? t(kind.label) : j.kind)
  return j.season || j.episode ? `${name} · ${t('tasks.now.episode', { season: j.season ?? 0, episode: j.episode ?? 0 })}` : name
}

/** How a play or a copy is made: direct, the video kept, or transcoded (to what height, on what). */
function makeText(j: RunningJob, t: T): string {
  switch (j.mode) {
    case 'direct':
      return t('tasks.now.direct')
    case 'remux':
      return t('tasks.now.remux')
    case 'copy':
      return j.kind === 'download' ? t('tasks.now.download.copy') : t('tasks.now.copy')
    case 'original':
      return t('tasks.now.download.original')
    case 'transcode': {
      const parts = [j.height ? t('tasks.now.transcodeTo', { height: j.height }) : t('tasks.now.transcode')]
      if (j.hevc) parts.push('HEVC')
      if (j.hw) parts.push(HW_NAMES[j.hw] ?? t('tasks.now.software'))
      return parts.join(', ')
    }
    default:
      return ''
  }
}

/** Whom it is for: the profile and the device («Анна, iPhone»). */
const whom = (j: RunningJob) => [j.user, j.device].filter(Boolean).join(', ')

/** What is left of it: «осталось ≈12 мин». */
export const left = (j: RunningJob, t: T) => (j.etaSec && j.etaSec > 0 ? t('tasks.now.eta', { time: humanMinutes(Math.max(1, j.etaSec / 60)) }) : '')

/** A running row's details: how it is done, how fast, for whom, where the viewer is, what is left, why it stands. */
export function runningLine(j: RunningJob, t: T): string {
  const kind = kindOf(j.kind)
  const parts: string[] = []
  switch (j.kind) {
    case 'playback':
    case 'deviceCopy':
    case 'download':
      // the kind's name is the line's subject when a title took the label
      if (j.kind !== 'playback' && j.title) parts.push(t(kind!.label))
      parts.push(makeText(j, t))
      break
    case 'import':
      if (j.source) parts.push(serviceName(j.source))
      if (j.mode === 'matching' || j.mode === 'downloading') parts.push(t(`tasks.now.import.${j.mode}`))
      break
    case 'migrate':
      parts.push(t(j.mode === 'dryRun' ? 'tasks.now.migrate.dryRun' : 'tasks.now.migrate.run'))
      break
    case 'scan':
      break
    default:
      if (j.title && kind) parts.push(t(kind.label))
      // the compression's stage: «Подбор качества»
      if (j.kind === 'optimize') parts.push(phaseName(j.phase, t))
  }
  // an addon's hint says how its download goes: next to what is done
  if (j.subtitle && j.kind === 'addon') parts.push(j.subtitle)
  if (j.speed) parts.push(t('tasks.now.speed', { n: j.speed.toLocaleString(locale(), { maximumFractionDigits: 1, minimumFractionDigits: 1 }) }))
  if (j.bytesTotal && j.bytesDone !== undefined && j.kind !== 'optimize') parts.push(t('tasks.now.bytes', { done: formatSize(j.bytesDone), total: formatSize(j.bytesTotal) }))
  else if (j.bytesTotal && j.kind === 'optimize') parts.push(formatSize(j.bytesTotal))
  if (j.bytesPerSec) parts.push(formatRate(j.bytesPerSec))
  const who = whom(j)
  if (who) parts.push(who)
  if (j.positionSec !== undefined && j.durationSec) parts.push(t('tasks.now.position', { at: clock(j.positionSec), total: clock(j.durationSec) }))
  if (j.state) parts.push(t(`tasks.now.state.${j.state}` as Key))
  else if (j.kind === 'scan' && j.startedAt) parts.push(t('tasks.now.since', { ago: ago(j.startedAt) }))
  const rest = left(j, t)
  if (rest) parts.push(rest)
  // an episode's own name, a track's album: last, the first to be cut on a phone
  if (j.subtitle && j.kind !== 'addon') parts.push(t('tasks.now.quoted', { text: j.subtitle }))
  const line = parts.filter(Boolean).join(' · ')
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

/** How much of a task is done, 0–1; null when it has nothing to count. */
const share = (done: number, total: number): number | null => (total > 0 ? Math.min(1, Math.max(0, done / total)) : null)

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
          const value = j.percent !== undefined && j.kind !== 'playback' && j.state !== 'queued' ? formatPercent(Math.floor(j.percent)) : ''
          const bar = runningBar(j, title, t)
          const glyph = kind?.glyph ?? 'sliders'
          const tint = kind?.tint ?? 'gray'
          return j.link ? (
            <ListLinkRow key={j.id} to={j.link} icon={glyph} tint={tint} label={title} hint={line} value={value} progress={bar} clamp />
          ) : (
            <ListRow key={j.id} leading={<SettingsIcon glyph={glyph} tint={tint} />} label={title} hint={line} value={value} progress={bar} clamp />
          )
        })
      )}
    </GroupedSection>
  )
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
    document.title = `${tr('manage.section.processing')} — ${APP_NAME}`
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

  // every row alike: the tile, the name on one line and its detail on two at most, the percent and the chevron at the
  // trailing edge; a waiting heavy task's round button stands before the percent, on the same line
  const row = (key: string, label: string, glyph: SettingsGlyph, tint: SettingsTint, line: string, share: number | null, to: string, queue?: TaskQueue) => {
    const action = queueAction(queue)
    // how much is done is the row's bar, as «Сейчас» draws its work: the trailing edge keeps the button and the chevron
    const bar: RowProgress | undefined = share === null ? undefined : { value: share, label: t('tasks.now.progressOf', { name: label }), tone: 'label' }
    if (action) {
      const labelId = `${ids}-${key}`
      return (
        <ListRow
          key={key}
          id={labelId}
          leading={<SettingsIcon glyph={glyph} tint={tint} />}
          label={label}
          hint={line}
          clamp
          progress={bar}
          disclosure={to ? { label: t('tasks.open', { name: label }), onOpen: () => navigate(to) } : null}
        >
          <IconButton
            icon={action === 'runNow' ? 'play' : 'calendar'}
            size="xs"
            tone="accent"
            label={t(`tasks.${action}`)}
            loading={busy === key}
            disabled={busy !== ''}
            aria-describedby={labelId}
            onClick={() => void press(key, action)}
          />
        </ListRow>
      )
    }
    return to ? (
      <ListLinkRow key={key} icon={glyph} tint={tint} label={label} hint={line} clamp progress={bar} onOpen={() => navigate(to)} />
    ) : (
      <ListRow key={key} leading={<SettingsIcon glyph={glyph} tint={tint} />} label={label} hint={line} clamp progress={bar} disclosure={null} />
    )
  }

  return (
    <section aria-labelledby="tasks-title">
      <header className={m.header}>
        <h2 id="tasks-title" className={m.title}>
          {t('manage.section.processing')}
        </h2>
      </header>
      {error && <Notice tone="destructive">{error}</Notice>}
      {problem && <Notice tone="destructive">{problem}</Notice>}
      {!view && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('tasks.loading')}
        </div>
      )}
      {view && <RunningGroup running={view.running ?? []} />}
      {view && (
        <GroupedSection title={t('manage.section.tasks')} footer={t('tasks.footer')}>
          {view.scan && row('scan', t('tasks.scan'), 'stack', 'indigo', scanLine(view.scan, t), null, '/manage/settings/library')}
          {view.voclean &&
            row(
              'voclean',
              t('settings.voclean.group'),
              'speaker',
              'purple',
              vocleanLine(view.voclean, t, view.vocleanQueue),
              share(view.voclean.done, view.voclean.done + view.voclean.queued),
              VOCLEAN_QUEUE_PATH,
              view.vocleanQueue,
            )}
          {view.workers.map((w) => {
            const known = WORKERS[w.id]
            return row(w.id, known ? t(known.label) : w.id, known?.glyph ?? 'sliders', known?.tint ?? 'gray', workerLine(w, t), share(w.done, w.total), known?.to ?? '', w.queue)
          })}
          {/* a server that does not report the compression's worker still has its page */}
          {!view.workers.some((w) => w.id === 'optimize') && <ListLinkRow icon="collapse" tint="green" label={t('tasks.optimize')} to={COMPRESSION_PATH} />}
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
