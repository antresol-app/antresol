// What an administrator sees where the button would be while the voice service is not there: that it is not set
// up, why, and the block to add to the server's compose file (it holds this server's own key and secret).
// Nobody else is told anything: for them there is no button.
import type { TogetherConfig } from '../api/types'
import { CopyBlock } from '../components/storage/CopyBlock'
import { useT } from '../i18n'
import { Sheet } from '../ui/Sheet'

export function VoiceSetupSheet({ admin, onClose, container }: { admin: NonNullable<TogetherConfig['admin']>; onClose: () => void; container?: HTMLElement | null }) {
  const t = useT()
  return (
    <Sheet
      title={t('wt.setup.title')}
      message={admin.reason ? `${admin.reason}. ${t('wt.setup.message')}` : t('wt.setup.message')}
      role="dialog"
      size="wide"
      container={container}
      dismissOnOutside
      onCancel={onClose}
      actions={[{ label: t('common.close'), kind: 'cancel', run: onClose }]}
    >
      <CopyBlock text={admin.block} stacked />
    </Sheet>
  )
}
