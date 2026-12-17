// What the session says over the picture besides the capsule: the wait (the film dimmed, a card with a face and a
// word for each: «на месте», «загружает»; «Начать без них» after 20 s), what somebody else did («Папа: пауза», with
// the face) and, while the controls are hidden, who is speaking.
import type { TogetherMember } from '../api/types'
import { Avatar } from '../components/Avatar'
import { useT } from '../i18n'
import { Button } from '../ui/Button'
import type { Caption, TogetherView } from './engine'
import styles from './TogetherOverlay.module.css'

export interface TogetherOverlayProps {
  view: TogetherView
  /** Everyone of the session, to put a face to a name. */
  people: TogetherMember[]
  /** The player's controls are on screen (then the capsule shows who speaks). */
  chromeShown: boolean
  /** The capsule's row of reactions is open: what is said stands below it, not under it. */
  pickerOpen?: boolean
  onStartWithout: () => void
}

function captionText(t: ReturnType<typeof useT>, c: Caption) {
  switch (c.kind) {
    case 'pause':
      return t('wt.caption.pause', { name: c.name })
    case 'play':
      return t('wt.caption.play', { name: c.name })
    case 'seek':
      return t('wt.caption.seek', { name: c.name })
    case 'next':
      return t('wt.caption.next', { name: c.name })
  }
}

const FACE = 32
const NOTE_FACE = 24
/** Stands for the name while a line is cut around it (a private-use character no text holds). */
const MARK = '\uE000'

/** A line with a name in it: a name too long for the screen gives way (an ellipsis), the words around it stay. */
function Line({ make, name }: { make: (name: string) => string; name: string }) {
  const [before = '', after = ''] = make(MARK).split(MARK)
  return (
    <span className={styles.text}>
      {before && <span className={styles.rest}>{before}</span>}
      <span className={styles.name}>{name}</span>
      {after && <span className={styles.rest}>{after}</span>}
    </span>
  )
}

/** Who is in the session and how far each one is: ready, loading (came, no picture yet), or not come. */
function waitingPeople(people: TogetherMember[], holders: number[]) {
  return people
    .filter((m) => m.status === 'joined' || m.status === 'invited')
    .map((m) => ({ m, state: !holders.includes(m.id) ? ('ready' as const) : m.status === 'joined' ? ('loading' as const) : ('joining' as const) }))
}

export function TogetherOverlay({ view, people, chromeShown, pickerOpen, onStartWithout }: TogetherOverlayProps) {
  const t = useT()
  const speakerId = !chromeShown ? view.speaking[0] : undefined
  const who = speakerId !== undefined ? people.find((m) => m.id === speakerId) : undefined
  const by = view.caption ? people.find((m) => m.id === view.caption!.by) : undefined
  const wait = view.waiting
  return (
    <>
      {wait && (
        // the film is dimmed and held: the card takes the place of the player's centre buttons (which hide)
        <div className={styles.wait}>
          <div className={`${styles.box} glass`} role="status" data-testid="together-wait">
            <p className={styles.title}>{t('wt.wait', { names: wait.names.join(', ') })}</p>
            <ul className={styles.who}>
              {waitingPeople(people, wait.ids).map(({ m, state }) => {
                const word = t(`wt.wait.${state}`)
                return (
                  <li key={m.id} className={styles.person} data-state={state} aria-label={t('wt.wait.person', { name: m.name, state: word })}>
                    <Avatar name={m.name} avatar={m.avatar} photo={m.photo} size={FACE} className={styles.face} />
                    <span className={styles.state} aria-hidden>
                      {word}
                    </span>
                  </li>
                )
              })}
            </ul>
            {wait.canStartWithout && (
              <Button size="small" variant="secondary" onClick={onStartWithout}>
                {t('wt.startWithout')}
              </Button>
            )}
          </div>
        </div>
      )}
      <div className={styles.notes} data-picker={pickerOpen || undefined} aria-live="polite">
        {view.caption && (
          <p key={view.caption.key} className={`${styles.note} glass`}>
            {by && <Avatar name={by.name} avatar={by.avatar} photo={by.photo} size={NOTE_FACE} />}
            <Line make={(name) => captionText(t, { ...view.caption!, name })} name={view.caption.name} />
          </p>
        )}
        {who && (
          <p className={`${styles.note} glass`}>
            <Avatar name={who.name} avatar={who.avatar} photo={who.photo} size={NOTE_FACE} />
            <Line make={(name) => t('wt.speaking', { name })} name={who.name} />
            {/* the room's level, drawn as the mock's four bars */}
            <span className={styles.level} aria-hidden>
              <i />
              <i />
              <i />
              <i />
            </span>
          </p>
        )}
      </div>
    </>
  )
}
