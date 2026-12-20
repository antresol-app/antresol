// «Саша зовёт смотреть «Дюна»» [Смотреть] [Позже]: the banner of an invitation, in the open app. It comes with the
// server's together.invited event and, when the event stream (re)opens, from the sessions this profile is asked to
// (an invitation stands 30 minutes). One instance stands over the whole signed-in app (the route table's gate), not
// in the shell: the players and the reader cover the window with no shell around them, and somebody who is watching
// alone is asked there too. `over`: on a page it hangs under the navigation, over a full-window screen at the top
// centre under the capsule's line; in full screen it moves into the full-screen element (nothing outside it is drawn).
import { useCallback, useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { useNavigate } from 'react-router'
import { getTogetherSessions } from '../api/client'
import { onEvents } from '../api/events'
import type { TogetherEventData, TogetherSession } from '../api/types'
import { useT } from '../i18n'
import { useSession } from '../state/session'
import { Button } from '../ui/Button'
import { Notice } from '../ui/Notice'
import styles from './InviteBanner.module.css'

interface Invitation {
  sessionId: number
  from: string
  title: string
  itemId: number
}

/** The sessions this profile is asked to and has not answered. */
function invitations(list: TogetherSession[], me: number): Invitation[] {
  return list
    .filter((s) => s.members.some((m) => m.id === me && m.status === 'invited'))
    .map((s) => ({ sessionId: s.id, from: s.from?.name ?? s.host.name, title: s.item.title, itemId: s.item.id }))
}

/** The element that is full screen now, if any (the player draws its own layer then, and only that one). */
function fullscreenHost(): HTMLElement | null {
  const d = document as Document & { webkitFullscreenElement?: Element | null }
  const el = d.fullscreenElement ?? d.webkitFullscreenElement ?? null
  return el instanceof HTMLElement ? el : null
}

function useFullscreenHost(): HTMLElement | null {
  const [host, setHost] = useState(fullscreenHost)
  useEffect(() => {
    const on = () => setHost(fullscreenHost())
    document.addEventListener('fullscreenchange', on)
    document.addEventListener('webkitfullscreenchange', on)
    return () => {
      document.removeEventListener('fullscreenchange', on)
      document.removeEventListener('webkitfullscreenchange', on)
    }
  }, [])
  return host
}

export function InviteBanner({ over = 'page' }: { over?: 'page' | 'window' }) {
  const t = useT()
  const fullscreen = useFullscreenHost()
  const navigate = useNavigate()
  const { user } = useSession()
  const me = user?.id ?? 0
  const [asked, setAsked] = useState<Invitation[]>([])
  // «Позже»: not asked about again on this page. Nothing is declined: the invitation stands on the server until it expires.
  const [later, setLater] = useState<ReadonlySet<number>>(new Set())

  // what stands now: the invitations the server holds for this profile (an older server has none: 404, nothing)
  const refresh = useCallback(() => {
    if (!me) return
    getTogetherSessions().then(
      (list) => setAsked(Array.isArray(list) ? invitations(list, me) : []),
      () => undefined,
    )
  }, [me])

  useEffect(() => {
    if (!me) return
    return onEvents(
      (e) => {
        if (e.type === 'open') return refresh()
        const d = e.data as TogetherEventData
        if (e.type === 'together.invited' && d?.item) {
          const inv: Invitation = { sessionId: d.sessionId, from: d.from?.name ?? '', title: d.item.title, itemId: d.item.id }
          setAsked((a) => [...a.filter((x) => x.sessionId !== inv.sessionId), inv])
        } else {
          // joined elsewhere, declined, ended: the list says what still stands
          refresh()
        }
      },
      ['open', 'together.invited', 'together.changed', 'together.ended'],
    )
  }, [me, refresh])

  const first = asked.find((x) => !later.has(x.sessionId))
  if (!first) return null
  const drop = () => setAsked((a) => a.filter((x) => x.sessionId !== first.sessionId))
  const banner = (
    <div className={`${styles.banner} glass`} data-over={over} data-testid="together-invite">
      <Notice
        tone="plain"
        icon="together"
        title={t('wt.banner.title', { name: first.from, title: first.title })}
        actions={
          <>
            <Button
              size="small"
              onClick={() => {
                drop()
                navigate(`/watch/${first.itemId}?together=${first.sessionId}`)
              }}
            >
              {t('common.watch')}
            </Button>
            <Button
              variant="plain"
              size="small"
              onClick={() => setLater((l) => new Set(l).add(first.sessionId))}
            >
              {t('wt.banner.later')}
            </Button>
          </>
        }
      />
    </div>
  )
  return fullscreen ? createPortal(banner, fullscreen) : banner
}
