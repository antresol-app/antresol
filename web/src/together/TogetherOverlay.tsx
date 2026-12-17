// What the session says over the picture besides the capsule: the wait («Ждём …», «Начать без него» after 20 s),
// what somebody else did («… ставит паузу») and, while the controls are hidden, who is speaking.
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

export function TogetherOverlay({ view, people, chromeShown, onStartWithout }: TogetherOverlayProps) {
  const t = useT()
  const speaker = !chromeShown ? view.speaking[0] : undefined
  const who = speaker ? people.find((m) => m.name === speaker) : undefined
  return (
    <>
      {view.waiting && (
        <div className={styles.wait}>
          <div className={`${styles.box} glass-strong`} role="status" data-testid="together-wait">
            <p className={styles.title}>{t('wt.wait', { names: view.waiting.names.join(', ') })}</p>
            {view.waiting.canStartWithout && (
              <Button size="small" variant="secondary" onClick={onStartWithout}>
                {t('wt.startWithout', { count: view.waiting.names.length })}
              </Button>
            )}
          </div>
        </div>
      )}
      <div className={styles.notes} aria-live="polite">
        {view.caption && (
          <p key={view.caption.key} className={`${styles.note} glass-clear`}>
            {captionText(t, view.caption)}
          </p>
        )}
        {speaker && (
          <p className={`${styles.note} glass-clear`}>
            {who && <Avatar name={who.name} avatar={who.avatar} photo={who.photo} size={24} />}
            {t('wt.speaking', { name: speaker })}
          </p>
        )}
      </div>
    </>
  )
}
