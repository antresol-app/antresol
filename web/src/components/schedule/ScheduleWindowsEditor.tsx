// When a background job may run: «Когда никто не смотрит» or «Только в
// заданные часы», and in the second case the windows — weekdays and a from/to
// time of day — in the server's time zone (`zone`, as the API names it). Two
// rows of a GroupedSection: the choice (named by `label`) and the windows.
// The value is controlled; every edit is reported whole. A window with no day
// would never run, so its last day stays; the only window cannot be removed
// (switching back is how a schedule is given up); switching to windows with
// none makes the first. `to` at or before `from` runs overnight.
import { locale, useT } from '../../i18n'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { IconButton } from '../../ui/IconButton'
import { ListRow } from '../../ui/List'
import { SegmentedControl } from '../../ui/SegmentedControl'
import { TextField } from '../../ui/TextField'
import styles from './ScheduleWindowsEditor.module.css'

/** A time of day on some weekdays (0 is Sunday); "HH:MM". */
export interface ScheduleWindow {
  days: number[]
  from: string
  to: string
}

export interface ScheduleValue {
  mode: 'now' | 'windows'
  windows: ScheduleWindow[]
}

/** The zone the server's times of day are in, as its settings endpoints name it. */
export interface ServerZone {
  /** the IANA name; "" when the server knows none */
  timeZone: string
  /** the offset from UTC now, "UTC+1" or "UTC+5:30" */
  utcOffset: string
}

/** The weekdays as a week starts here: Monday first, Sunday (0) last. */
const WEEK = [1, 2, 3, 4, 5, 6, 0]
/** A window added by hand: every night, the quiet hours. */
const NEW_WINDOW: ScheduleWindow = { days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '07:00' }

/** «пн», «Mon»: a weekday's short name in the interface language. */
const dayName = (d: number) => new Intl.DateTimeFormat(locale(), { weekday: 'short' }).format(new Date(2024, 0, 7 + d))

export function ScheduleWindowsEditor({ label, value, onChange, zone }: { label: string; value: ScheduleValue; onChange: (v: ScheduleValue) => void; zone: ServerZone }) {
  const t = useT()
  const { mode } = value
  // a server that has no windows yet may send null instead of a list
  const windows = value.windows ?? []
  const setWindows = (next: ScheduleWindow[]) => onChange({ mode, windows: next })
  const patchWindow = (i: number, patch: Partial<ScheduleWindow>) => setWindows(windows.map((w, j) => (j === i ? { ...w, ...patch } : w)))

  return (
    <>
      <ListRow stack label={label}>
        <SegmentedControl
          label={label}
          segments={[
            // a phone has no room for the two sentences side by side
            { value: 'now', label: t('schedule.now'), short: t('schedule.now.short') },
            { value: 'windows', label: t('schedule.windows'), short: t('schedule.windows.short') },
          ]}
          value={mode}
          onChange={(m) => onChange({ mode: m, windows: m === 'windows' && windows.length === 0 ? [NEW_WINDOW] : windows })}
        />
      </ListRow>
      {mode === 'windows' && (
        <ListRow wide label={t('schedule.window.zone', { timeZone: [zone.timeZone, zone.utcOffset].filter(Boolean).join(', ') })}>
          <div className={styles.windows}>
            {windows.map((w, i) => (
              <div key={i} className={styles.window} role="group" aria-label={t('schedule.window', { n: i + 1 })}>
                <Chips
                  multiple
                  label={t('schedule.window.days')}
                  chips={WEEK.map((d) => ({ value: String(d), label: dayName(d) }))}
                  value={w.days.map(String)}
                  onChange={(d, on) => {
                    const days = on ? [...w.days, Number(d)] : w.days.filter((x) => x !== Number(d))
                    if (days.length > 0) patchWindow(i, { days: days.sort((a, b) => a - b) })
                  }}
                />
                <div className={styles.times}>
                  <TextField type="time" size="small" hideLabel label={t('schedule.window.from')} value={w.from} required onChange={(e) => e.target.value && patchWindow(i, { from: e.target.value })} />
                  <span aria-hidden>–</span>
                  <TextField type="time" size="small" hideLabel label={t('schedule.window.to')} value={w.to} required onChange={(e) => e.target.value && patchWindow(i, { to: e.target.value })} />
                  {windows.length > 1 && <IconButton icon="close" size="xs" variant="plain" label={t('schedule.window.remove', { n: i + 1 })} onClick={() => setWindows(windows.filter((_, j) => j !== i))} />}
                </div>
              </div>
            ))}
            <div>
              <Button size="small" variant="secondary" icon="plus" onClick={() => setWindows([...windows, NEW_WINDOW])}>
                {t('schedule.window.add')}
              </Button>
            </div>
          </div>
        </ListRow>
      )}
    </>
  )
}
