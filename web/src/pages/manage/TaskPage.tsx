// One background task of «Обработка медиатеки» (/manage/processing/task/:id):
// what its row leaves out — how much is done, what it is on, when it last ran,
// what is wrong — with «Запустить сейчас» while it waits, and the way to its
// settings. The scan has what the library held at the last one.
import { useEffect } from 'react'
import { Navigate, useParams } from 'react-router'
import { APP_NAME } from '../../brand'
import type { LibraryStatus, TaskProgress } from '../../api/types'
import { formatPercent, locale, useT, type Key } from '../../i18n'
import { ago } from '../../state/format'
import { GroupedSection, ListLinkRow, ListRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Spinner } from '../../ui/Spinner'
import { SettingsBackLink } from './Manage'
import { COMPRESSION_PATH, scanValue, TaskRunRows, taskPath, useTasks, VOCLEAN_QUEUE_PATH, WORKERS, workerValue } from './Tasks'
import m from './Manage.module.css'

const capital = (s: string) => s.charAt(0).toLocaleUpperCase(locale()) + s.slice(1)
const num = (n: number) => n.toLocaleString(locale())

function ScanRows({ s }: { s: LibraryStatus }) {
  const t = useT()
  const state = scanValue(s, t)
  const counts: [Key, number][] = [
    ['tasks.count.movies', s.movies],
    ['tasks.count.episodes', s.episodes],
    ['tasks.count.albums', s.albums],
    ['tasks.count.books', s.books],
  ]
  return (
    <GroupedSection>
      {state.text && <ListRow label={t('tasks.status')} value={state.text} status={s.error || undefined} statusTone="warning" />}
      {s.finishedAt && <ListRow label={t('tasks.lastRun')} value={capital(ago(s.finishedAt))} />}
      {s.finishedAt && counts.filter(([, n]) => n > 0).map(([label, n]) => <ListRow key={label} label={t(label)} value={num(n)} />)}
      {!state.text && !s.finishedAt && <ListRow label={t('tasks.lastRun')} value={t('tasks.never')} />}
    </GroupedSection>
  )
}

function WorkerRows({ w, tasks }: { w: TaskProgress; tasks: ReturnType<typeof useTasks> }) {
  const t = useT()
  const state = workerValue(w, t)
  // a waiting task's state is said by its own rows, beside the button
  const waits = w.queue?.urgent ? w.queue.state !== undefined : w.queue?.state !== undefined && w.queue.state !== 'running'
  return (
    <GroupedSection>
      {state.text && (!waits || state.tone) && <ListRow label={t('tasks.status')} value={state.text} status={w.error} statusTone="warning" />}
      {w.total > 0 && (
        <ListRow
          label={t('tasks.done')}
          value={t('tasks.now.bytes', { done: num(w.done), total: num(w.total) })}
          progress={w.running && w.done < w.total ? { value: w.done / w.total, label: t('tasks.done') } : undefined}
        />
      )}
      {w.now && <ListRow label={w.now} value={formatPercent(w.nowPercent ?? 0)} clamp />}
      {(w.lastRun || !w.running) && <ListRow label={t('tasks.lastRun')} value={w.lastRun ? capital(ago(w.lastRun)) : t('tasks.never')} />}
      <TaskRunRows id={w.id} tasks={tasks} said={state.tone !== undefined} />
    </GroupedSection>
  )
}

export function TaskPage() {
  const t = useT()
  const id = useParams().id ?? ''
  const tasks = useTasks()
  const { view, error, problem } = tasks
  const known = WORKERS[id]
  const title = known ? t(known.label) : id
  useEffect(() => {
    document.title = `${title} — ${APP_NAME}`
  }, [title])
  const path = taskPath(id)
  if (path === COMPRESSION_PATH || path === VOCLEAN_QUEUE_PATH) return <Navigate to={path} replace />
  const worker = view?.workers.find((w) => w.id === id)
  if (view && !worker && !(id === 'scan' && view.scan)) return <Navigate to="/manage/processing" replace />
  return (
    <section aria-labelledby="task-title">
      <SettingsBackLink to="/manage/processing" label={t('manage.section.processing')} />
      <header className={m.header}>
        <h2 id="task-title" className={m.title}>
          {title}
        </h2>
      </header>
      {(problem || error) && <Notice tone="destructive">{problem || error}</Notice>}
      {!view && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('tasks.loading')}
        </div>
      )}
      {id === 'scan' && view?.scan && <ScanRows s={view.scan} />}
      {worker && <WorkerRows w={worker} tasks={tasks} />}
      {known?.to && (
        <GroupedSection>
          <ListLinkRow label={t('tasks.settingsOf')} to={known.to} />
        </GroupedSection>
      )}
    </section>
  )
}
