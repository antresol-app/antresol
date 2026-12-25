// «Настройки сервера → Обработка»: what the server makes of the files. The
// section's own screen (Settings.tsx) is a list of links with their values
// (ProcessingLinks) and the scrub previews' switch; each link opens a short
// page of its own (ProcessingPart): «Перекодирование», «Сжатие медиатеки» with
// its «Дополнительно», «Очищенные озвучки».
import { useEffect, useState } from 'react'
import { Navigate, useParams } from 'react-router'
import { APP_NAME } from '../../brand'
import { getTranscoding } from '../../api/client'
import { getOptimize, type OptimizeSettings } from '../../api/optimize'
import type { TranscodingView } from '../../api/types'
import { useT, type Key } from '../../i18n'
import { GroupedSection, ListLinkRow } from '../../ui/List'
import { DialogueSection } from './DialogueSettings'
import { SettingsBackLink } from './Manage'
import { OptimizeSection } from './OptimizeSettings'
import { statusProblem, TranscodingSection } from './TranscodingSettings'
import { VocleanSection } from './VocleanSettings'
import m from './Manage.module.css'

export const PROCESSING_SETTINGS_PATH = '/manage/settings/processing'

/** The pages, by the last part of the address: the title, the page above and the rows. */
const PARTS: Record<string, { title: Key; up?: { to: string; label: Key }; body: () => React.ReactElement }> = {
  transcoding: { title: 'settings.group.transcoding', body: () => <TranscodingSection /> },
  compression: { title: 'optimize.group', body: () => <OptimizeSection /> },
  advanced: { title: 'settings.advanced', up: { to: `${PROCESSING_SETTINGS_PATH}/compression`, label: 'optimize.group' }, body: () => <OptimizeSection advanced /> },
  cleaning: { title: 'settings.voclean.group', body: () => <VocleanSection /> },
  dialogue: { title: 'settings.dialogue.group', body: () => <DialogueSection /> },
}

/** The way to each page, with what is set there; a value that could not be read is left out. */
export function ProcessingLinks() {
  const t = useT()
  const [tc, setTc] = useState<TranscodingView | null>(null)
  const [opt, setOpt] = useState<OptimizeSettings | null>(null)
  useEffect(() => {
    const ac = new AbortController()
    const none = () => undefined
    getTranscoding(ac.signal).then((v) => v?.status && setTc(v), none)
    getOptimize(ac.signal).then((v) => v?.settings?.video && setOpt(v.settings), none)
    return () => ac.abort()
  }, [])
  const broken = tc && statusProblem(tc, t) !== ''
  return (
    <GroupedSection>
      <ListLinkRow
        icon="playRect"
        tint="red"
        label={t('settings.group.transcoding')}
        value={tc ? t(broken || tc.status.mode === 'none' ? 'settings.tc.status.cpuName' : 'settings.tc.status.gpuName') : undefined}
        valueTone={broken ? 'warning' : undefined}
        to={`${PROCESSING_SETTINGS_PATH}/transcoding`}
      />
      <ListLinkRow icon="collapse" tint="green" label={t('optimize.group')} value={opt ? t(opt.auto || opt.autoLibrary ? 'optimize.mode.auto' : 'optimize.mode.manual') : undefined} to={`${PROCESSING_SETTINGS_PATH}/compression`} />
      <ListLinkRow icon="speaker" tint="purple" label={t('settings.voclean.group')} to={`${PROCESSING_SETTINGS_PATH}/cleaning`} />
      <ListLinkRow icon="speaker" tint="blue" label={t('settings.dialogue.group')} to={`${PROCESSING_SETTINGS_PATH}/dialogue`} />
    </GroupedSection>
  )
}

export function ProcessingPart() {
  const t = useT()
  const part = PARTS[useParams().part ?? '']
  const title = part ? t(part.title) : ''
  useEffect(() => {
    if (title) document.title = `${title} — ${APP_NAME}`
  }, [title])
  if (!part) return <Navigate to={PROCESSING_SETTINGS_PATH} replace />
  return (
    <section aria-labelledby="processing-part-title">
      <SettingsBackLink to={part.up?.to ?? PROCESSING_SETTINGS_PATH} label={t(part.up?.label ?? 'settings.group.processing')} />
      <header className={m.header}>
        <h2 id="processing-part-title" className={m.title}>
          {title}
        </h2>
      </header>
      {part.body()}
    </section>
  )
}
