// «Настройки сервера → Обработка → Очищенные озвучки» (what the server makes
// of the files, not what the library holds): «Обработать всю медиатеку» (the
// old files whenever nobody watches, not only in the heavy tasks' window) and
// «Перепроверить неподходящие» (the not eligible and given-up tracks measured
// again; «Неподходящие дорожки» opens them with their reasons, VocleanTracks.tsx),
// and how many are cleaned, waiting, failed or not eligible (the same
// counts «Задачи» sums up in one line, pages/manage/Tasks.tsx, whose row
// leads here). Under it «Локальные аудиомодели»: the switch of the models that
// clean stereo voice-overs and name untagged tracks, their download and the
// deleting of their files. Its own endpoint (/api/admin/voclean), not the
// settings object.
import { useState } from 'react'
import { deleteAudioModels, errorText, getVoclean, setAudioModels, setVocleanBackfill } from '../../api/client'
import type { AudioModels, VocleanStatus } from '../../api/types'
import { formatPercent, useT } from '../../i18n'
import { formatSize } from '../../state/format'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../../ui/List'
import { Toggle } from '../../ui/Toggle'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'
import { VOCLEAN_TRACKS_PATH } from './VocleanTracks'

/** How often the counts are read again while the section is open. */
export const VOCLEAN_POLL_MS = 10_000
/** While the models download. */
export const VOCLEAN_DOWNLOAD_POLL_MS = 2_000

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
  const [busy, setBusy] = useState<'' | 'backfill' | 'recheck' | 'models'>('')

  usePolling(
    (signal) =>
      getVoclean(signal).then(
        (v) => {
          setSt(v)
          setError('')
        },
        (e: unknown) => !signal.aborted && setError(errorText(e, t('settings.voclean.loadFailed'))),
      ),
    st?.models?.state === 'downloading' ? VOCLEAN_DOWNLOAD_POLL_MS : VOCLEAN_POLL_MS,
  )

  const send = async (what: 'backfill' | 'recheck' | 'models', call: () => Promise<VocleanStatus>) => {
    setBusy(what)
    try {
      setSt(await call())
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

  const models = st.models
  return (
    <>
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
            void send('backfill', () => setVocleanBackfill({ on, recheck: false }))
          }}
        />
      </ListRow>
      <ListLinkRow label={t('settings.voclean.recheck')} value={String(st.notEligible + st.failed)} to={VOCLEAN_TRACKS_PATH} />
      <ListSelectRow
        tone="accent"
        label={t('settings.voclean.recheck.button')}
        // a file waiting for a language has nothing measured to check again
        disabled={busy !== '' || st.notEligible - (st.noLanguage ?? 0) + st.failed === 0}
        onSelect={() => void send('recheck', () => setVocleanBackfill({ on: st.backfill, recheck: true }))}
      />
    </GroupedSection>
    {models && (
      <ModelRows
        models={models}
        busy={busy !== ''}
        onSwitch={(on) => {
          setSt({ ...st, models: { ...models, on } })
          void send('models', () => setAudioModels(on))
        }}
        onDelete={() => void send('models', deleteAudioModels)}
      />
    )}
    </>
  )
}

/** «Локальные аудиомодели»: the switch, the download and its errors, the files of switched-off models. */
function ModelRows({ models, busy, onSwitch, onDelete }: { models: AudioModels; busy: boolean; onSwitch: (on: boolean) => void; onDelete: () => void }) {
  const t = useT()
  const label = t('settings.voclean.models')
  // switched off, the switch is still offered where it cannot run: to turn it off
  const offered = !models.problem || models.on
  return (
    <GroupedSection>
      <ListRow
        label={label}
        hint={t('settings.voclean.models.hint', { size: formatSize(models.total) })}
        status={models.problem ? t(`settings.voclean.models.${models.problem}`) : undefined}
        statusTone="warning"
      >
        {offered && <Toggle label={label} checked={models.on} disabled={busy} onChange={onSwitch} />}
      </ListRow>
      {models.on && !models.problem && models.state === 'downloading' && (
        <ListRow
          label={t('settings.voclean.models.downloading')}
          hint={t('settings.voclean.models.downloaded', { done: formatSize(models.done), total: formatSize(models.total) })}
          progress={{ value: models.total ? models.done / models.total : 0, label: t('settings.voclean.models.downloading') }}
        />
      )}
      {models.on && !models.problem && (models.state === 'failed' || models.state === 'absent') && (
        <ListRow label={t(models.state === 'failed' ? 'settings.voclean.models.failed' : 'settings.voclean.models.missing')} status={models.error} statusTone="warning">
          <Button size="small" variant="secondary" disabled={busy} onClick={() => onSwitch(true)}>
            {t('common.retry')}
          </Button>
        </ListRow>
      )}
      {models.on && !models.problem && models.state === 'ready' && <ListRow label={t('settings.voclean.models.ready')} value={formatSize(models.total)} />}
      {!models.on && models.stored > 0 && (
        <ListSelectRow tone="destructive" label={t('settings.voclean.models.delete', { size: formatSize(models.stored) })} disabled={busy} onSelect={onDelete} />
      )}
    </GroupedSection>
  )
}
