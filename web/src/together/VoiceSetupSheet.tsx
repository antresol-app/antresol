// How an administrator turns Watch Together on, in «Настройки сервера» (TogetherSettings): the voice service's block
// for the server's compose file (it holds this server's own key and secret, and the address the server then reaches
// it by), the ports to open, and why the service was not found. Shown nowhere else: for everybody else, and in the
// player, a server without the voice service has nothing new.
import type { TogetherConfig } from '../api/types'
import { CopyBlock } from '../components/storage/CopyBlock'
import { useT } from '../i18n'
import { Sheet } from '../ui/Sheet'

export function VoiceSetupSheet({ admin, found, onClose }: { admin: NonNullable<TogetherConfig['admin']>; found: boolean; onClose: () => void }) {
  const t = useT()
  return (
    <Sheet
      title={t('wt.admin.title')}
      message={found ? t('wt.setup.found') : [admin.reason, t('wt.setup.message')].filter(Boolean).join('. ')}
      role="dialog"
      size="wide"
      dismissOnOutside
      onCancel={onClose}
      actions={[{ label: t('common.close'), kind: 'cancel', run: onClose }]}
    >
      <CopyBlock text={admin.block} stacked />
    </Sheet>
  )
}
