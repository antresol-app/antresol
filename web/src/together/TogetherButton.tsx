// «Смотреть вместе» on a title's page: the round button among the title's actions, there only while the voice
// service answers. It asks whom to call, opens the session and goes to the player in it (the player joins the room).
import { useState } from 'react'
import { useNavigate } from 'react-router'
import { createTogether } from '../api/client'
import { useT } from '../i18n'
import { IconButton } from '../ui/IconButton'
import { useTogetherConfig } from './access'
import { InviteSheet } from './InviteSheet'

export function TogetherButton({ itemId }: { itemId: number }) {
  const cfg = useTogetherConfig()
  if (!cfg?.available) return null
  return <Starter itemId={itemId} />
}

function Starter({ itemId }: { itemId: number }) {
  const t = useT()
  const navigate = useNavigate()
  const [open, setOpen] = useState(false)
  return (
    <>
      <IconButton size="lg" icon="together" label={t('wt.button')} tile onClick={() => setOpen(true)} />
      {open && (
        <InviteSheet
          itemId={itemId}
          onClose={() => setOpen(false)}
          onInvite={async (ids) => {
            const s = await createTogether(itemId, ids)
            navigate(`/watch/${itemId}?together=${s.id}`)
          }}
        />
      )}
    </>
  )
}
