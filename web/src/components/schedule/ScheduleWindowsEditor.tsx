// When a background job may run: «Когда никто не смотрит» or «Только в
// заданные часы», and in the second case the windows — weekdays and a from/to
// time of day — in the server's time zone (`zone`, as the API names it). Two
// rows of a GroupedSection: the choice (named by `label`, a pop-up: three
// sentences do not fit a phone as segments) and the windows.
// The value is controlled; every edit is reported whole. A window with no day
// would never run, so its last day stays; the only window with days cannot be
// removed (switching back is how a schedule is given up); switching to windows
// with none makes the first. An added window has no day yet and says so: the
// caller saves the value without it (`savable`) until one is chosen. `to` at
// or before `from` runs overnight.
// `inherit`: a third choice, listed last, that leaves the hours to another
// setting («Как у тяжёлых задач»): the value's mode is then 'inherit', and its
// windows are kept for the return to «По расписанию». `names` words the
// first two choices again where «Только в заданные часы» is not what the
// setting means.
import { locale, useT } from '../../i18n'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { IconButton } from '../../ui/IconButton'
import { ListRow } from '../../ui/List'
import { Select } from '../../ui/Select'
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

/** A schedule that may also leave the hours to another setting (the editor's `inherit`). */
export interface InheritableSchedule {
  mode: 'inherit' | 'now' | 'windows'
  windows: ScheduleWindow[]
}

/** A choice's name, and its shorter one for phones. */
export interface ScheduleChoice {
  label: string
  short?: string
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
/** The window a schedule starts with: every night, the quiet hours. */
const FIRST_WINDOW: ScheduleWindow = { days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '07:00' }
/** A window added by hand: its days are the viewer's to choose (all of them would repeat the first). */
const NEW_WINDOW: ScheduleWindow = { ...FIRST_WINDOW, days: [] }

/** The schedule as the server takes it: without the windows that have no day yet. */
export const savable = <V extends { windows: ScheduleWindow[] }>(v: V): V => ({ ...v, windows: (v.windows ?? []).filter((w) => w.days.length > 0) })

/** A choice as the pop-up lists it: its short name, and the full one as the menu's second line. */
const choice = (value: string, c: ScheduleChoice) => ({ value, label: c.short ?? c.label, detail: c.short ? c.label : undefined })

/** «пн», «Mon»: a weekday's short name in the interface language. */
const dayName = (d: number) => new Intl.DateTimeFormat(locale(), { weekday: 'short' }).format(new Date(2024, 0, 7 + d))

export interface ScheduleWindowsEditorProps<V extends { mode: string; windows: ScheduleWindow[] }> {
  label: string
  value: V
  onChange: (v: V) => void
  zone: ServerZone
  /** The third choice, which hands the hours to another setting (V's mode then has 'inherit'). */
  inherit?: ScheduleChoice
  /** The first two choices as this setting names them. */
  names?: { now?: ScheduleChoice; windows?: ScheduleChoice }
}

export function ScheduleWindowsEditor<V extends { mode: string; windows: ScheduleWindow[] }>({ label, value, onChange, zone, inherit, names }: ScheduleWindowsEditorProps<V>) {
  const t = useT()
  const { mode } = value
  // a server that has no windows yet may send null instead of a list
  const windows = value.windows ?? []
  const setWindows = (next: ScheduleWindow[]) => onChange({ ...value, mode, windows: next })
  const now = names?.now ?? { label: t('schedule.now'), short: t('schedule.now.short') }
  const onWindows = names?.windows ?? { label: t('schedule.windows'), short: t('schedule.windows.short') }
  const patchWindow = (i: number, patch: Partial<ScheduleWindow>) => setWindows(windows.map((w, j) => (j === i ? { ...w, ...patch } : w)))
  const unfinished = windows.some((w) => w.days.length === 0)
  // a window may go while another one with days stays
  const removable = (i: number) => windows.some((w, j) => j !== i && w.days.length > 0)

  return (
    <>
      <ListRow label={label}>
        <Select
          label={label}
          placement="bottom-end"
          value={mode}
          options={[
            // the pop-up's button has room for the short word, its menu spells the choice out
            choice('now', now),
            choice('windows', onWindows),
            ...(inherit ? [choice('inherit', inherit)] : []),
          ]}
          onChange={(m) => onChange({ ...value, mode: m, windows: m === 'windows' && windows.length === 0 ? [FIRST_WINDOW] : windows })}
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
                  {windows.length > 1 && <IconButton icon="close" size="xs" variant="plain" disabled={!removable(i)} label={t('schedule.window.remove', { n: i + 1 })} onClick={() => setWindows(windows.filter((_, j) => j !== i))} />}
                </div>
                {w.days.length === 0 && <p className={styles.hint}>{t('schedule.window.noDays')}</p>}
              </div>
            ))}
            <div>
              <Button size="small" variant="secondary" icon="plus" disabled={unfinished} onClick={() => setWindows([...windows, NEW_WINDOW])}>
                {t('schedule.window.add')}
              </Button>
            </div>
          </div>
        </ListRow>
      )}
    </>
  )
}
