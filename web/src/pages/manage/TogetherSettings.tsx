// «Смотреть вместе» (Настройки сервера → Внешние сервисы, admin): is the voice service of the feature found, and how to
// turn the feature on (VoiceSetupSheet: the compose block with this server's key, the address for the server, the
// ports). The only place its setup is shown: a server without the voice service has no button, no notice and no
// topic anywhere else. Data: GET /api/me/together/config, whose `admin` part comes to administrators whether or not
// the feature is on (without it, or on a server that does not have the route, the card is not drawn).
import { useCallback, useEffect, useState } from 'react'
import { getTogetherConfig } from '../../api/client'
import type { TogetherConfig } from '../../api/types'
import { DOCS_URL } from '../../brand'
import { useT } from '../../i18n'
import { GroupedSection, ListLinkRow } from '../../ui/List'
import { VoiceSetupSheet } from '../../together/VoiceSetupSheet'

export function TogetherSection() {
  const t = useT()
  const [config, setConfig] = useState<TogetherConfig | null>(null)
  const [open, setOpen] = useState(false)
  const load = useCallback((signal?: AbortSignal) => {
    getTogetherConfig(signal).then(
      (c) => !signal?.aborted && setConfig(c),
      () => !signal?.aborted && setConfig(null),
    )
  }, [])
  useEffect(() => {
    const ac = new AbortController()
    load(ac.signal)
    return () => ac.abort()
  }, [load])
  const admin = config?.admin
  if (!config || !admin) return null
  return (
    <>
      <GroupedSection
        title={t('wt.admin.title')}
        footer={
          <>
            {t('wt.admin.footer')}{' '}
            <a href={`${DOCS_URL}together.html`} target="_blank" rel="noreferrer">
              {t('wt.admin.docs')}
            </a>
          </>
        }
      >
        <ListLinkRow
          label={t('wt.admin.service')}
          hint={config.available ? undefined : admin.reason || undefined}
          value={config.available ? t('wt.admin.found') : t('wt.admin.notFound')}
          valueTone={config.available ? 'success' : 'warning'}
          onOpen={() => setOpen(true)}
        />
      </GroupedSection>
      {open && (
        <VoiceSetupSheet
          admin={admin}
          found={config.available}
          onClose={() => {
            setOpen(false)
            // set up meanwhile: the status is asked again
            load()
          }}
        />
      )}
    </>
  )
}
