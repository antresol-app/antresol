// The capsule over the picture, top centre (the owner's variant A): the avatars of those in the session (the one
// speaking has a soft ring), the microphone, the reactions and the way out. It hides with the player's other
// controls. A microphone that is not allowed shows crossed out, and pressing it says how to allow it.
import { useEffect, useState } from 'react'
import type { TogetherMember } from '../api/types'
import { Avatar } from '../components/Avatar'
import { useT } from '../i18n'
import { IconButton } from '../ui/IconButton'
import { REACTIONS, type Reaction } from './protocol'
import styles from './TogetherCapsule.module.css'

export interface TogetherCapsuleProps {
  /** Those in the session now, this profile first. */
  people: TogetherMember[]
  /** Profile names of those speaking now. */
  speaking: string[]
  micOn: boolean
  /** The microphone is not allowed (or there is none): crossed out. */
  micDenied: boolean
  /** The player's controls are hidden: so is the capsule. */
  hidden: boolean
  onMic: () => void
  onReact: (e: Reaction) => void
  onLeave: () => void
  /** The reactions are open: the player keeps its controls on screen. */
  onOpenChange?: (open: boolean) => void
}

const AVATAR = 32

export function TogetherCapsule({ people, speaking, micOn, micDenied, hidden, onMic, onReact, onLeave, onOpenChange }: TogetherCapsuleProps) {
  const t = useT()
  const [picking, setPicking] = useState(false)
  useEffect(() => {
    if (hidden) setPicking(false)
  }, [hidden])
  useEffect(() => {
    onOpenChange?.(picking)
    return () => onOpenChange?.(false)
  }, [picking, onOpenChange])
  const crossed = !micOn
  return (
    <div className={styles.wrap} data-hidden={hidden || undefined}>
      <div className={`${styles.capsule} glass-clear`} role="group" aria-label={t('wt.capsule.aria')} data-testid="together-capsule">
        <ul className={styles.people}>
          {people.map((m) => (
            <li key={m.id} className={styles.person} data-speaking={speaking.includes(m.name) || undefined} aria-label={speaking.includes(m.name) ? t('wt.speaking', { name: m.name }) : m.name}>
              <Avatar name={m.name} avatar={m.avatar} photo={m.photo} size={AVATAR} />
            </li>
          ))}
        </ul>
        <span className={styles.sep} aria-hidden />
        <IconButton
          icon={crossed ? 'micSlash' : 'mic'}
          label={micDenied ? t('wt.mic.denied') : micOn ? t('wt.mic.off') : t('wt.mic.on')}
          size="sm"
          variant="plain"
          toggled={crossed}
          onClick={onMic}
        />
        <IconButton icon="smile" label={t('wt.react')} size="sm" variant="plain" toggled={picking} aria-expanded={picking} onClick={() => setPicking((p) => !p)} />
        <IconButton icon="leave" label={t('wt.leave')} size="sm" variant="plain" className={styles.leave} onClick={onLeave} />
      </div>
      {picking && (
        <div className={`${styles.reactions} glass-clear`} role="group" aria-label={t('wt.react')}>
          {REACTIONS.map((e) => (
            <IconButton
              key={e}
              icon={<span className={styles.emoji}>{e}</span>}
              label={t('wt.react.send', { emoji: e })}
              size="sm"
              variant="plain"
              onClick={() => {
                onReact(e)
                setPicking(false)
              }}
            />
          ))}
        </div>
      )}
    </div>
  )
}
