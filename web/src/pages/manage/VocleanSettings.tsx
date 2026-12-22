// «Настройки сервера → Обработка → Очищенные озвучки» (what the server makes
// of the files, not what the library holds): «Обработать всю медиатеку» (the
// old files whenever nobody watches, not only in the heavy tasks' window) and
// «Перепроверить неподходящие» (the not eligible and given-up tracks measured
// again; «Неподходящие дорожки» opens them with their reasons, VocleanTracks.tsx),
// and how many are cleaned, waiting, failed or not eligible (the same
// counts «Задачи» sums up in one line, pages/manage/Tasks.tsx, whose row
// leads here). Its own endpoint (/api/admin/voclean), not the settings object.
import { useState } from 'react'
import { errorText, getVoclean, setVocleanBackfill } from '../../api/client'
import type { VocleanStatus } from '../../api/types'
import { formatPercent, useT } from '../../i18n'
import { usePolling } from '../../state/usePolling'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../../ui/List'
import { Toggle } from '../../ui/Toggle'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'
import { VOCLEAN_TRACKS_PATH } from './VocleanTracks'

/** How often the counts are read again while the section is open. */
export const VOCLEAN_POLL_MS = 10_000

/** «98 из 259 · 37 %»: what is cleaned of what there is to clean. */
function doneValue(st: VocleanStatus, t: ReturnType<typeof useT>): string {
  const total = st.done + st.queued
  if (total === 0) return String(st.done)
  return t('settings.voclean.done.value', { done: st.done, total, percent: formatPercent(Math.floor((st.done / total) * 100)) })
}

export function VocleanSection() {
  const t = useT()
  const [st, setSt] = useState<VocleanStatus | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState<'' | 'backfill' | 'recheck'>('')

  usePolling(
    (signal) =>
      getVoclean(signal).then(
        (v) => {
          setSt(v)
          setError('')
        },
        (e: unknown) => !signal.aborted && setError(errorText(e, t('settings.voclean.loadFailed'))),
      ),
    VOCLEAN_POLL_MS,
  )

  const send = async (on: boolean, recheck: boolean) => {
    setBusy(recheck ? 'recheck' : 'backfill')
    try {
      setSt(await setVocleanBackfill({ on, recheck }))
      setError('')
    } catch (e) {
      setError(errorText(e, t('settings.voclean.saveFailed')))
    } finally {
      setBusy('')
    }
  }

  if (!st) {
    return (
      <GroupedSection title={t('settings.voclean.group')}>
        <ListRow label={t('settings.voclean.progress')}>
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
    <GroupedSection title={t('settings.voclean.group')} footer={t('settings.voclean.footer')}>
      {error && (
        <ListRow label={t('settings.voclean.group')} status={<span className={m.problem}>{error}</span>} />
      )}
      <ListRow label={t('settings.voclean.done')} value={doneValue(st, t)} />
      <ListRow label={t('settings.voclean.queued')} value={String(st.queued)} />
      {st.failed > 0 && <ListRow label={t('settings.voclean.failed')} value={String(st.failed)} />}
      <ListRow label={t('settings.voclean.backfill')} hint={t('settings.voclean.backfill.hint')}>
        <Toggle
          label={t('settings.voclean.backfill')}
          checked={st.backfill}
          disabled={busy !== ''}
          onChange={(on) => {
            setSt({ ...st, backfill: on })
            void send(on, false)
          }}
        />
      </ListRow>
      <ListLinkRow label={t('settings.voclean.recheck')} value={String(st.notEligible + st.failed)} to={VOCLEAN_TRACKS_PATH} />
      <ListSelectRow
        tone="accent"
        label={t('settings.voclean.recheck.button')}
        // a file waiting for a language has nothing measured to check again
        disabled={busy !== '' || st.notEligible - (st.noLanguage ?? 0) + st.failed === 0}
        onSelect={() => void send(st.backfill, true)}
      />
    </GroupedSection>
  )
}
