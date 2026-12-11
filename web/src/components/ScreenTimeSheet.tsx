// «Экранное время» of a kid profile (an administrator's, in «Профили»):
// today's time by title, the last seven days as bars, the limits (minutes
// a day for video and, separately, music and audiobooks; the allowed hours
// on weekdays and at weekends) and «Бонус на сегодня +30 мин». The bonus
// is given at once; the limits on «Сохранить».
import { useEffect, useId, useState } from 'react'
import { addScreenBonus, getScreenTime, saveScreenLimits, errorText } from '../api/client'
import type { ScreenLimits, ScreenReport, ScreenWindow } from '../api/types'
import { humanMinutes } from '../player/timeline'
import { locale, t as tr, useT } from '../i18n'
import { Button } from '../ui/Button'
import { GroupedSection, ListRow } from '../ui/List'
import { Notice } from '../ui/Notice'
import { NumberField } from '../ui/NumberField'
import { ProgressBar } from '../ui/ProgressBar'
import { Sheet } from '../ui/Sheet'
import { TextField } from '../ui/TextField'
import { Toggle } from '../ui/Toggle'
import { InlineError } from '../ui/InlineError'
import styles from './ScreenTimeSheet.module.css'

export interface ScreenTimeSheetProps {
  userId: number
  name: string
  onClose: () => void
}

/** The bonus of the button. */
export const BONUS_MIN = 30

const DEFAULT_WINDOW: ScreenWindow = { from: '08:00', to: '20:30' }

/** "1 ч 5 мин" of seconds ("0 мин" for nothing). */
export function spent(sec: number): string {
  const m = Math.round(sec / 60)
  return m <= 0 ? tr('player.time.min', { m: 0 }) : humanMinutes(m)
}

/** The weekday of a YYYY-MM-DD day, short, in the interface language. */
function weekday(day: string): string {
  const [y, m, d] = day.split('-').map(Number)
  return new Intl.DateTimeFormat(locale(), { weekday: 'short' }).format(new Date(y!, (m ?? 1) - 1, d ?? 1))
}

type Draft = {
  video: number
  videoOn: boolean
  audio: number
  audioOn: boolean
  weekday: ScreenWindow | null
  weekend: ScreenWindow | null
  dayStart: string
}

const draftOf = (l: ScreenLimits): Draft => ({
  video: l.videoMin ?? 60,
  videoOn: l.videoMin !== null,
  audio: l.audioMin ?? 60,
  audioOn: l.audioMin !== null,
  weekday: l.weekday,
  weekend: l.weekend,
  dayStart: l.dayStart || '04:00',
})

export function ScreenTimeSheet({ userId, name, onClose }: ScreenTimeSheetProps) {
  const t = useT()
  const id = useId()
  const [report, setReport] = useState<ScreenReport | null>(null)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [loadError, setLoadError] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    const ac = new AbortController()
    getScreenTime(userId, ac.signal).then(
      (r) => {
        setReport(r)
        setDraft(draftOf(r.limits))
      },
      (e: unknown) => !ac.signal.aborted && setLoadError(errorText(e, t('comp.screen.loadFailed'))),
    )
    return () => ac.abort()
  }, [userId, t])

  const change = (patch: Partial<Draft>) => setDraft((d) => (d ? { ...d, ...patch } : d))

  const save = async () => {
    if (!draft) return
    setBusy(true)
    setError('')
    try {
      await saveScreenLimits(userId, {
        videoMin: draft.videoOn ? draft.video : null,
        audioMin: draft.audioOn ? draft.audio : null,
        weekday: draft.weekday,
        weekend: draft.weekend,
        dayStart: draft.dayStart,
      })
      onClose()
    } catch (e) {
      setError(errorText(e, t('comp.screen.saveFailed')))
    } finally {
      setBusy(false)
    }
  }

  const bonus = async () => {
    setBusy(true)
    setError('')
    try {
      setReport(await addScreenBonus(userId, BONUS_MIN))
    } catch (e) {
      setError(errorText(e, t('comp.screen.saveFailed')))
    } finally {
      setBusy(false)
    }
  }

  const v = report?.status.video
  const max = Math.max(60, ...(report?.days ?? []).map((d) => d.videoSec + d.audioSec))
  const hours = (key: 'weekday' | 'weekend', label: string) => {
    if (!draft) return null
    const w = draft[key]
    const time = (part: 'from' | 'to') => (
      <TextField
        type="time"
        size="small"
        hideLabel
        label={`${label}: ${t(`comp.screen.${part}`)}`}
        value={w![part]}
        required
        onChange={(e) => e.target.value && change({ [key]: { ...w!, [part]: e.target.value } })}
      />
    )
    return (
      <>
        <ListRow label={label}>
          <Toggle label={`${label}: ${t('comp.screen.hoursOn')}`} checked={w !== null} onChange={(on) => change({ [key]: on ? DEFAULT_WINDOW : null })} />
        </ListRow>
        {w && <ListRow label={t('comp.screen.from')}>{time('from')}</ListRow>}
        {w && <ListRow label={t('comp.screen.to')}>{time('to')}</ListRow>}
      </>
    )
  }
  const minutes = (on: boolean, value: number, label: string, set: (p: Partial<Draft>) => void, k: 'video' | 'audio') => (
    <>
      <ListRow label={label}>
        <Toggle label={`${label}: ${t('comp.screen.limitOn')}`} checked={on} onChange={(x) => set({ [`${k}On`]: x })} />
      </ListRow>
      {on && (
        <ListRow label={t('comp.screen.minutes')}>
          <NumberField label={t('comp.screen.minutes')} value={value} min={0} max={1440} chars={4} onChange={(n) => set({ [k]: n })} />
        </ListRow>
      )}
    </>
  )

  return (
    <Sheet
      title={t('comp.screen.titleFor', { name })}
      role="dialog"
      size="wide"
      busy={busy}
      onCancel={onClose}
      actions={[
        { label: t('common.cancel'), kind: 'cancel', run: onClose },
        { label: t('common.save'), kind: 'primary', disabled: !draft, run: () => void save() },
      ]}
    >
      <div className={styles.form}>
        {!report && !loadError && (
          <p className={styles.hint} role="status">
            {t('common.loading')}
          </p>
        )}
        {loadError && (
          <InlineError>
            {loadError}
          </InlineError>
        )}
        {report && report.passwordless.length > 0 && (
          <Notice>{t('comp.screen.passwordless', { names: report.passwordless.join(', ') })}</Notice>
        )}
        {report && v && (
          <section className={styles.section} aria-labelledby={`${id}-today`}>
            <h3 className={styles.label} id={`${id}-today`}>
              {t('comp.screen.today')}
            </h3>
            <p className={styles.big}>
              {v.limitMin !== null
                ? t('comp.screen.usedOf', { used: spent(v.usedSec), limit: humanMinutes(v.limitMin + v.bonusMin) || spent(0) })
                : t('comp.screen.used', { used: spent(v.usedSec) })}
            </p>
            {v.limitMin !== null && <ProgressBar value={v.usedSec / Math.max(60, (v.limitMin + v.bonusMin) * 60)} />}
            {report.status.audio && <p className={styles.hint}>{t('comp.screen.listened', { used: spent(report.status.audio.usedSec) })}</p>}
            {v.message && <p className={styles.hint}>{v.message}</p>}
            <div className={styles.row}>
              <Button size="small" variant="secondary" icon="plus" disabled={busy} onClick={() => void bonus()}>
                {t('comp.screen.bonus')}
              </Button>
              {v.bonusMin > 0 && <span className={styles.hint}>{t('comp.screen.bonusGiven', { time: humanMinutes(v.bonusMin) })}</span>}
            </div>
            {report.titles.length === 0 ? (
              <p className={styles.hint}>{t('comp.screen.nothing')}</p>
            ) : (
              <GroupedSection>
                {report.titles.map((x) => (
                  <ListRow key={`${x.category}-${x.itemId}`} label={x.title || '—'} value={spent(x.seconds)} />
                ))}
              </GroupedSection>
            )}
          </section>
        )}
        {report && (
          <section className={styles.section} aria-labelledby={`${id}-week`}>
            <h3 className={styles.label} id={`${id}-week`}>
              {t('comp.screen.week')}
            </h3>
            <ol className={styles.chart}>
              {report.days.map((d) => {
                const sec = d.videoSec + d.audioSec
                return (
                  <li key={d.day} className={styles.bar} aria-label={t('comp.screen.weekAria', { day: weekday(d.day), time: spent(sec) })}>
                    <span className={styles.barTrack} aria-hidden>
                      <span className={styles.barFill} style={{ height: `${(sec / max) * 100}%` }} />
                    </span>
                    <span className={styles.barDay} aria-hidden>
                      {weekday(d.day)}
                    </span>
                  </li>
                )
              })}
            </ol>
          </section>
        )}
        {draft && (
          <GroupedSection id={`${id}-limits`} title={t('comp.screen.limits')} footer={t('comp.screen.note')}>
            {minutes(draft.videoOn, draft.video, t('comp.screen.video'), change, 'video')}
            {minutes(draft.audioOn, draft.audio, t('comp.screen.audio'), change, 'audio')}
            {hours('weekday', t('comp.screen.weekday'))}
            {hours('weekend', t('comp.screen.weekend'))}
            <ListRow label={t('comp.screen.dayStart')} hint={t('comp.screen.dayStartHint')}>
              <TextField
                type="time"
                size="small"
                hideLabel
                label={t('comp.screen.dayStart')}
                value={draft.dayStart}
                required
                onChange={(e) => e.target.value && change({ dayStart: e.target.value })}
              />
            </ListRow>
          </GroupedSection>
        )}
        {error && (
          <InlineError>
            {error}
          </InlineError>
        )}
      </div>
    </Sheet>
  )
}
