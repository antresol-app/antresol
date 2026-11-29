// «Настройки сервера → Тяжёлые задачи»: when the heavy background tasks work
// through the old library — whenever nobody watches, or only in set weekly
// windows, in the server's time zone. New files and what a person asked for
// are processed at any time nobody watches. A change saves at once
// (/api/settings/heavy, its own endpoint). What each task does now is on
// «Задачи» (pages/manage/Tasks.tsx).
import { useEffect, useRef, useState } from 'react'
import { errorText } from '../../api/client'
import { getHeavy, saveHeavy, type HeavySettings } from '../../api/heavy'
import { savable, ScheduleWindowsEditor, type ScheduleValue } from '../../components/schedule/ScheduleWindowsEditor'
import { useT } from '../../i18n'
import { GroupedSection, ListRow } from '../../ui/List'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'

export function HeavyWindowSection() {
  const t = useT()
  const [view, setView] = useState<HeavySettings | null>(null)
  const [error, setError] = useState('')
  // the number of the last change: what is read after a failed save never replaces a newer one
  const changes = useRef(0)

  /** The setting as the server holds it; false: it did not say. */
  const read = async (signal?: AbortSignal) => {
    const at = changes.current
    const v = await getHeavy(signal)
    // an answer that is not the setting (a proxy's page) is no setting
    if (!v?.schedule) return false
    if (at === changes.current) setView(v)
    return true
  }

  useEffect(() => {
    const ac = new AbortController()
    const failed = (e?: unknown) => !ac.signal.aborted && setError(errorText(e, t('settings.heavy.loadFailed')))
    read(ac.signal).then((ok) => ok || failed(), failed)
    return () => ac.abort()
  }, [t])

  const change = (schedule: ScheduleValue) => {
    changes.current++
    setView((v) => v && { ...v, schedule })
    // a window still without days stays on screen only
    saveHeavy(savable(schedule)).then(
      () => setError(''),
      (e: unknown) => {
        setError(errorText(e, t('settings.heavy.saveFailed')))
        // what the server holds is what the rows show
        read().catch(() => undefined)
      },
    )
  }

  if (!view) {
    return (
      <GroupedSection>
        <ListRow label={t('settings.heavy.label')}>
          {error ? (
            <span className={m.problem} role="alert">
              {error}
            </span>
          ) : (
            <span className={m.spinnerRow} role="status">
              <Spinner track className={m.spinner} />
            </span>
          )}
        </ListRow>
      </GroupedSection>
    )
  }

  return (
    <>
      {error && (
        <div className={m.problem} role="alert">
          {error}
        </div>
      )}
      <GroupedSection footer={t('settings.heavy.footer')}>
        <ScheduleWindowsEditor label={t('settings.heavy.label')} value={view.schedule} onChange={change} zone={view} />
      </GroupedSection>
    </>
  )
}
