// «Продолжить на TV» in the player's bar: the place being watched goes to a
// TV of the house, which shows it as an offer. The button is there only while
// there is a TV to send to (GET /api/sendto/targets; an older server has none):
// with one TV a tap sends at once, with several a menu by device name, the
// last used first. Once the offer is out the player pauses and says where it
// went; a refusal says why (the server's words) and the video plays on. The
// toast stands inside the player: it covers the page, and a full screen shows
// nothing else.
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { errorText, getSendTargets, sendTo } from '../api/client'
import type { SendTarget, SendToPayload } from '../api/types'
import { useT } from '../i18n'
import { portalHost } from '../ui/floating'
import { IconButton } from '../ui/IconButton'
import { Menu, MenuItem } from '../ui/Menu'
import { Toast } from '../ui/Toast'
import styles from './SendToTV.module.css'

/** How long the confirmation (or the reason) stays. */
const NOTE_MS = 4000

/** The TV sent to last first; those never sent to keep their order (the server's: the one on most recently first). */
export function lastUsedFirst(list: SendTarget[]): SendTarget[] {
  const at = (x: SendTarget) => (x.lastUsed ? Date.parse(x.lastUsed) || 0 : 0)
  return [...list].sort((a, b) => at(b) - at(a))
}

export interface SendToTVProps {
  /** What is sent: a library movie or episode, or an addon's title. */
  what: SendToPayload
  /** The profile's own place now, seconds on the whole timeline. */
  position: () => number
  /** The offer is out: the player stops here. */
  onSent: () => void
  /** The menu of several TVs opened or closed (the controls stay while it is open). */
  onMenuOpenChange?: (open: boolean) => void
}

interface Note {
  key: number
  text: string
  error: boolean
}

export function SendToTV({ what, position, onSent, onMenuOpenChange }: SendToTVProps) {
  const t = useT()
  const [targets, setTargets] = useState<SendTarget[]>([])
  const [note, setNote] = useState<Note | null>(null)
  const [busy, setBusy] = useState(false)
  const anchor = useRef<HTMLSpanElement>(null)
  const sending = useRef(false)
  const seq = useRef(0)

  useEffect(() => {
    const ac = new AbortController()
    getSendTargets(ac.signal).then(
      (list) => !ac.signal.aborted && setTargets(Array.isArray(list) ? lastUsedFirst(list) : []),
      () => {}, // none to send to (an older server has no such route, or it did not answer): no button
    )
    return () => ac.abort()
  }, [])

  // the layer the toast stands in: the player's, found once the button is there
  const [host, setHost] = useState<HTMLElement | null>(null)
  const has = targets.length > 0
  useLayoutEffect(() => {
    if (has) setHost(portalHost(anchor.current))
  }, [has])

  useEffect(() => {
    if (!note) return
    const id = window.setTimeout(() => setNote(null), NOTE_MS)
    return () => window.clearTimeout(id)
  }, [note])

  const say = (text: string, error: boolean) => setNote({ key: ++seq.current, text, error })

  const send = async (tv: SendTarget) => {
    if (sending.current) return // one offer at a time: a second tap waits for the first
    sending.current = true
    setBusy(true)
    try {
      const sec = position()
      const sent = await sendTo(tv.deviceKey, what, Number.isFinite(sec) ? Math.max(0, Math.round(sec * 1000)) : 0)
      // the next list has this TV on top
      setTargets((l) => lastUsedFirst(l.map((x) => (x.deviceKey === tv.deviceKey ? { ...x, lastUsed: new Date().toISOString() } : x))))
      onSent()
      say(t('player.sendto.sent', { device: sent.deviceName || tv.name }), false)
    } catch (e) {
      say(errorText(e, t('player.sendto.failed')), true)
    } finally {
      sending.current = false
      setBusy(false)
    }
  }

  if (!has) return null
  const label = t('player.sendto.button')
  const button = (extra?: object) => <IconButton icon="sendTV" label={label} size="sm" material="clear" aria-busy={busy || undefined} {...extra} />
  return (
    <span ref={anchor} className={styles.anchor}>
      {targets.length === 1 ? (
        button({ onClick: () => void send(targets[0]!) })
      ) : (
        <Menu
          label={t('player.sendto.choose')}
          placement="top-end"
          onOpenChange={onMenuOpenChange}
          trigger={(p) => button(p)}
        >
          {(close) =>
            targets.map((tv) => (
              <MenuItem
                key={tv.deviceKey}
                label={tv.name}
                onSelect={() => {
                  close()
                  void send(tv)
                }}
              />
            ))
          }
        </Menu>
      )}
      {host && (
        <Toast container={host} messageKey={note?.key} tone={note?.error ? 'error' : 'default'} className={styles.toast}>
          {note?.text}
        </Toast>
      )}
    </span>
  )
}
