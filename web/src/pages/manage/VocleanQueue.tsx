// «Обработка медиатеки → Очищенные озвучки» (admin): what the cleaning is on
// — its title, what is left or why it stands, a bar with the percent —
// and the files after it in the order they are taken («Далее»), then the ways
// to the tracks it left out and to its settings, and «Проверить сейчас»: the
// library is looked through for new voice-overs at once, not at the next pass
// (left out while a file is cleaned: the queue is read again after each).
// Opened from «Сейчас» and from the background tasks' row. Read again while
// the page is open.
import { useEffect, useState } from 'react'
import { APP_NAME } from '../../brand'
import { checkVoclean, errorText, getVocleanQueue } from '../../api/client'
import type { VocleanLine } from '../../api/types'
import { formatPercent, locale, useT } from '../../i18n'
import { usePolling } from '../../state/usePolling'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { SettingsIcon } from '../../ui/SettingsIcon'
import { Spinner } from '../../ui/Spinner'
import { SettingsBackLink } from './Manage'
import m from './Manage.module.css'
import { runningBar, runningLine, runningTitle, TaskRunGroup } from './Tasks'
import { VOCLEAN_TRACKS_PATH } from './VocleanTracks'

/** How often the line is read again while the page is open. */
export const VOCLEAN_QUEUE_POLL_MS = 3000

export function VocleanQueue() {
  const t = useT()
  const [line, setLine] = useState<VocleanLine | null>(null)
  const [error, setError] = useState('')
  // «Проверить сейчас»: what the queue's checkedAt must reach for the press to be answered (0: not pressed)
  const [after, setAfter] = useState(0)
  const [sending, setSending] = useState(false)
  const [problem, setProblem] = useState('')

  useEffect(() => {
    document.title = `${t('settings.voclean.group')} — ${APP_NAME}`
  }, [t])
  usePolling(
    (signal) =>
      getVocleanQueue(signal).then(
        (v) => {
          if (signal.aborted) return
          setLine(v)
          setError('')
        },
        (e: unknown) => {
          if (!signal.aborted) setError(errorText(e, t('tasks.voclean.loadFailed')))
        },
      ),
    VOCLEAN_QUEUE_POLL_MS,
    { key: after },
  )

  const check = async () => {
    setSending(true)
    setProblem('')
    try {
      setAfter((await checkVoclean()).after)
    } catch (e) {
      setProblem(errorText(e, t('tasks.actionFailed')))
    } finally {
      setSending(false)
    }
  }
  const at = line?.checkedAt ?? 0
  const checking = sending || (after > 0 && at < after)
  const said = checking
    ? t('tasks.voclean.checking')
    : after > 0
      ? t('optimize.recheck.found', { time: new Date(at).toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit' }) })
      : ''

  const now = line?.now
  const more = line?.more ?? 0
  return (
    <section aria-labelledby="voclean-queue-title">
      <SettingsBackLink to="/manage/processing" label={t('manage.section.processing')} />
      <header className={m.header}>
        <h2 id="voclean-queue-title" className={m.title}>
          {t('settings.voclean.group')}
        </h2>
      </header>
      {(problem || error) && <Notice tone="destructive">{problem || error}</Notice>}
      {!line && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('tasks.voclean.loading')}
        </div>
      )}
      {line && (
        <GroupedSection title={t('tasks.now.title')} id="voclean-now">
          {now ? (
            <ListRow
              leading={<SettingsIcon glyph="speaker" tint="purple" />}
              label={runningTitle(now, t)}
              hint={now.state || now.etaSec ? runningLine(now, t) : undefined}
              value={now.percent !== undefined ? formatPercent(Math.floor(now.percent)) : ''}
              progress={runningBar(now, runningTitle(now, t), t)}
              clamp
            />
          ) : (
            <ListRow label={<span className={m.nowEmpty}>{t('tasks.now.none')}</span>} />
          )}
        </GroupedSection>
      )}
      <TaskRunGroup id="voclean" />
      {line && (
        <GroupedSection title={t('tasks.voclean.next', { count: line.queue.length + more })} id="voclean-next">
          {line.queue.length === 0 && <ListRow label={<span className={m.nowEmpty}>{t('tasks.voclean.none')}</span>} />}
          {line.queue.map((j) => (
            <ListRow key={j.id} label={runningTitle(j, t)} clamp />
          ))}
          {more > 0 && <ListRow label={<span className={m.nowEmpty}>{t('tasks.voclean.more', { count: more })}</span>} />}
        </GroupedSection>
      )}
      <GroupedSection footer={said ? <span role="status">{said}</span> : undefined}>
        <ListLinkRow icon="speaker" tint="gray" label={t('settings.voclean.list.title')} to={VOCLEAN_TRACKS_PATH} />
        <ListLinkRow icon="cpu" tint="gray" label={t('tasks.voclean.settings')} to="/manage/settings/processing/cleaning" />
        {line && !now && <ListSelectRow tone="accent" label={t('tasks.voclean.check')} disabled={checking} onSelect={() => void check()} />}
      </GroupedSection>
    </section>
  )
}
