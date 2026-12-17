// «Смотреть вместе»: whom to ask (the owner's variant B). The server's profiles as faces, three to a row, the name
// under each: a tap marks one with a blue tick, «Позвать (N)» asks the marked. A grey face is somebody who may not
// watch this title; a tap on it says why, in a line under the faces (inside the sheet, clear of the button). Those
// already in the session are not offered again. The sheet only chooses: the caller opens the session.
import { useEffect, useMemo, useRef, useState } from 'react'
import { errorText, getTogetherPeople } from '../api/client'
import type { TogetherPerson } from '../api/types'
import { Avatar } from '../components/Avatar'
import { Icon } from '../components/Icon'
import { useT } from '../i18n'
import { IconButton } from '../ui/IconButton'
import { InlineError } from '../ui/InlineError'
import { Sheet } from '../ui/Sheet'
import { Spinner } from '../ui/Spinner'
import styles from './InviteSheet.module.css'

/** How long the reason of a grey face stays. */
const NOTE_MS = 4000
const FACE = 64

export interface InviteSheetProps {
  /** The title the session is on: the server says for each profile whether it may watch it. */
  itemId: number
  /** Asks the profiles; resolves when it is done (the caller closes the sheet), rejects with what to tell. */
  onInvite: (ids: number[]) => Promise<void>
  onClose: () => void
  /** Where the sheet is drawn: the player's root, which a full screen shows. */
  container?: HTMLElement | null
  /** Profiles already in the session (joined, or asked and not answered): not offered again. */
  exclude?: readonly number[]
}

export function InviteSheet({ itemId, onInvite, onClose, container, exclude }: InviteSheetProps) {
  const t = useT()
  const [all, setAll] = useState<TogetherPerson[] | null>(null)
  const [loadError, setLoadError] = useState('')
  const [chosen, setChosen] = useState<number[]>([])
  const [note, setNote] = useState<{ key: number; text: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const seq = useRef(0)

  useEffect(() => {
    const ac = new AbortController()
    getTogetherPeople(itemId, ac.signal).then(
      (list) => !ac.signal.aborted && setAll(Array.isArray(list) ? list : []),
      (e: unknown) => !ac.signal.aborted && setLoadError(errorText(e, t('wt.sheet.loadFailed'))),
    )
    return () => ac.abort()
    // the list is of the title it opened on
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [itemId])

  // those already here are left out: the sheet asks only whom it can still ask
  const people = useMemo(() => (all && exclude && exclude.length > 0 ? all.filter((p) => !exclude.includes(p.id)) : all), [all, exclude])

  useEffect(() => {
    if (!note) return
    const id = window.setTimeout(() => setNote(null), NOTE_MS)
    return () => window.clearTimeout(id)
  }, [note])

  const tap = (p: TogetherPerson) => {
    if (!p.ok) {
      setNote({ key: ++seq.current, text: t('wt.person.cannot', { name: p.name, reason: p.reason ?? t('wt.person.noReason') }) })
      return
    }
    setError('')
    setNote(null)
    setChosen((c) => (c.includes(p.id) ? c.filter((x) => x !== p.id) : [...c, p.id]))
  }

  const submit = async () => {
    if (chosen.length === 0 || busy) return
    setBusy(true)
    setError('')
    try {
      await onInvite(chosen)
    } catch (e) {
      setError(errorText(e, t('wt.sheet.failed')))
      setBusy(false)
    }
  }

  return (
    <Sheet
      title={t('wt.sheet.title')}
      role="dialog"
      size="picker"
      container={container}
      busy={busy}
      // a choice, nothing typed: a swipe down or a tap outside closes it, as «Отмена» does
      dismissOnOutside
      onCancel={onClose}
      cornerAction={{ label: t('common.cancel'), run: onClose }}
      actions={[{ label: chosen.length > 0 ? t('wt.sheet.invite', { count: chosen.length }) : t('wt.sheet.inviteNone'), kind: 'primary', disabled: chosen.length === 0 || busy, run: () => void submit() }]}
    >
      {people === null && !loadError && <Spinner track label={t('common.loading')} />}
      {loadError && <InlineError>{loadError}</InlineError>}
      {all && people && people.length === 0 && <p className={styles.empty}>{all.length === 0 ? t('wt.sheet.nobody') : t('wt.sheet.allHere')}</p>}
      {people && people.length > 0 && (
        <ul className={styles.row} aria-label={t('wt.sheet.title')}>
          {people.map((p) => {
            const on = chosen.includes(p.id)
            return (
              <li key={p.id} className={styles.cell} data-selected={on || undefined} data-unavailable={!p.ok || undefined}>
                <span className={styles.faceWrap}>
                  <IconButton
                    icon={<Avatar name={p.name} avatar={p.avatar} photo={p.photo} size={FACE} />}
                    label={p.ok ? t('wt.person.ask', { name: p.name }) : t('wt.person.cannot', { name: p.name, reason: p.reason ?? t('wt.person.noReason') })}
                    tooltip={p.name}
                    size="lg"
                    variant="plain"
                    aria-pressed={p.ok ? on : undefined}
                    aria-disabled={!p.ok || undefined}
                    className={styles.face}
                    onClick={() => tap(p)}
                  />
                  {on && (
                    <span className={styles.tick} aria-hidden>
                      <Icon name="check" size={10} strokeWidth={3.5} />
                    </span>
                  )}
                </span>
                <span className={styles.name}>{p.name}</span>
              </li>
            )
          })}
        </ul>
      )}
      {/* why a grey face is grey: a line in the sheet, so it never covers the faces or the button (a live region that
          stays mounted, so the words are read when they arrive) */}
      <p className={styles.reason} role="status">
        {note?.text}
      </p>
      {error && <InlineError className={styles.error}>{error}</InlineError>}
    </Sheet>
  )
}
