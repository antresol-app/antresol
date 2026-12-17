// «Смотреть вместе»: whom to ask (the owner's variant B). A row of the server's profiles as faces: a tap marks one
// with a blue tick, «Позвать (N)» asks the marked. A grey face is somebody who may not watch this title; a tap on it
// says why. The sheet only chooses: the caller opens the session.
import { useEffect, useRef, useState } from 'react'
import { errorText, getTogetherPeople } from '../api/client'
import type { TogetherPerson } from '../api/types'
import { Avatar } from '../components/Avatar'
import { Icon } from '../components/Icon'
import { useT } from '../i18n'
import { IconButton } from '../ui/IconButton'
import { InlineError } from '../ui/InlineError'
import { Sheet } from '../ui/Sheet'
import { Spinner } from '../ui/Spinner'
import { Toast } from '../ui/Toast'
import styles from './InviteSheet.module.css'

/** How long the reason of a grey face stays. */
const NOTE_MS = 4000
const FACE = 52

export interface InviteSheetProps {
  /** The title the session is on: the server says for each profile whether it may watch it. */
  itemId: number
  /** Asks the profiles; resolves when it is done (the caller closes the sheet), rejects with what to tell. */
  onInvite: (ids: number[]) => Promise<void>
  onClose: () => void
  /** Where the sheet and its note are drawn: the player's root, which a full screen shows. */
  container?: HTMLElement | null
}

export function InviteSheet({ itemId, onInvite, onClose, container }: InviteSheetProps) {
  const t = useT()
  const [people, setPeople] = useState<TogetherPerson[] | null>(null)
  const [loadError, setLoadError] = useState('')
  const [chosen, setChosen] = useState<number[]>([])
  const [note, setNote] = useState<{ key: number; text: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const seq = useRef(0)

  useEffect(() => {
    const ac = new AbortController()
    getTogetherPeople(itemId, ac.signal).then(
      (list) => !ac.signal.aborted && setPeople(Array.isArray(list) ? list : []),
      (e: unknown) => !ac.signal.aborted && setLoadError(errorText(e, t('wt.sheet.loadFailed'))),
    )
    return () => ac.abort()
    // the list is of the title it opened on
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [itemId])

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
    <>
      <Sheet
        title={t('wt.sheet.title')}
        role="dialog"
        size="wide"
        container={container}
        busy={busy}
        onCancel={onClose}
        actions={[
          { label: chosen.length > 0 ? t('wt.sheet.invite', { count: chosen.length }) : t('wt.sheet.inviteNone'), kind: 'primary', disabled: chosen.length === 0 || busy, run: () => void submit() },
          { label: t('common.cancel'), kind: 'cancel', run: onClose },
        ]}
      >
        {people === null && !loadError && <Spinner track label={t('common.loading')} />}
        {loadError && <InlineError>{loadError}</InlineError>}
        {people && people.length === 0 && <p className={styles.empty}>{t('wt.sheet.nobody')}</p>}
        {people && people.length > 0 && (
          <ul className={styles.row} aria-label={t('wt.sheet.title')}>
            {people.map((p) => {
              const on = chosen.includes(p.id)
              return (
                <li key={p.id} className={styles.cell} data-selected={on || undefined} data-unavailable={!p.ok || undefined}>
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
                      <Icon name="check" size={12} strokeWidth={3} />
                    </span>
                  )}
                  <span className={styles.name}>{p.name}</span>
                </li>
              )
            })}
          </ul>
        )}
        {error && <InlineError className={styles.error}>{error}</InlineError>}
      </Sheet>
      {/* mounted only with its words: the sheet makes what is beside it inert when it opens, and a region that was
          already there would be left out of what a screen reader hears */}
      {note && (
        <Toast container={container} messageKey={note.key}>
          {note.text}
        </Toast>
      )}
    </>
  )
}
