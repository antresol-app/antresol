// The capsule over the picture, top centre (the owner's variant A): the avatars of those in the session (the one
// speaking has a soft ring), the microphone, the reactions and the way out. It hides with the player's other
// controls. A microphone that is not allowed shows crossed out, and pressing it says how to allow it. While the voice
// room is not there it says «Нет связи», quietly, and the microphone waits.
import { useCallback, useEffect, useRef, useState } from 'react'
import type { TogetherMember } from '../api/types'
import { Avatar } from '../components/Avatar'
import { Icon, type IconName } from '../components/Icon'
import { formatPercent, useT } from '../i18n'
import { GLYPH_STROKE } from '../ui/Button'
import { IconButton } from '../ui/IconButton'
import { Menu, MenuSlider } from '../ui/Menu'
import type { TogetherView } from './engine'
import { REACTIONS, type Reaction } from './protocol'
import styles from './TogetherCapsule.module.css'

export interface TogetherCapsuleProps {
  /** Those in the session now, this profile first. */
  people: TogetherMember[]
  /** Profile ids of those speaking now. */
  speaking: number[]
  /** The voice room's link: not connected (reconnecting, lost) shows «Нет связи». */
  link: TogetherView['link']
  micOn: boolean
  /** The microphone is not allowed (or there is none): crossed out. */
  micDenied: boolean
  /** The player's controls are hidden: so is the capsule. */
  hidden: boolean
  /** The film/voices balance (0..1) of this device. */
  balance: number
  onBalance: (b: number) => void
  onMic: () => void
  onReact: (e: Reaction) => void
  onLeave: () => void
  /** The reactions or the sound panel are open: the player keeps its controls on screen. */
  onOpenChange?: (open: boolean) => void
}

const AVATAR = 34
/** The capsule's glyphs: a size up from the kit's small button's 18, as the owner's mock draws them. */
const GLYPH = 22

const percent = (b: number) => formatPercent(Math.round(b * 100))
// a stroke at every quarter of the balance, where the slider stops
const BALANCE_MARKS = [0, 0.25, 0.5, 0.75, 1].map((value) => ({ value }))

const glyph = (name: IconName) => <Icon name={name} size={GLYPH} strokeWidth={GLYPH_STROKE} />

export function TogetherCapsule({ people, speaking, link, micOn, micDenied, hidden, balance, onBalance, onMic, onReact, onLeave, onOpenChange }: TogetherCapsuleProps) {
  const t = useT()
  const [picking, setPicking] = useState(false)
  const [tuning, setTuning] = useState(false)
  const capsuleRef = useRef<HTMLDivElement>(null)
  const capsuleAnchor = useCallback(() => capsuleRef.current, [])
  useEffect(() => {
    if (hidden) setPicking(false)
  }, [hidden])
  useEffect(() => {
    onOpenChange?.(picking || tuning)
    return () => onOpenChange?.(false)
  }, [picking, tuning, onOpenChange])
  const crossed = !micOn
  const offline = link === 'reconnecting' || link === 'lost'
  return (
    <div className={styles.wrap} data-hidden={hidden || undefined}>
      <div ref={capsuleRef} className={`${styles.capsule} glass`} role="group" aria-label={t('wt.capsule.aria')} data-testid="together-capsule">
        <ul className={styles.people}>
          {people.map((m) => (
            <li key={m.id} className={styles.person} data-speaking={speaking.includes(m.id) || undefined} aria-label={speaking.includes(m.id) ? t('wt.speaking', { name: m.name }) : m.name}>
              <Avatar name={m.name} avatar={m.avatar} photo={m.photo} size={AVATAR} />
            </li>
          ))}
        </ul>
        {offline && (
          <span className={styles.offline} role="status">
            {t('wt.offline')}
          </span>
        )}
        <span className={styles.sep} aria-hidden />
        {/* the balance of the film and the voices: a small panel under the capsule; the slider acts at once */}
        <Menu
          label={t('wt.sound')}
          placement="bottom"
          anchor={capsuleAnchor}
          fit
          focusItem={false}
          pickList={false}
          onOpenChange={setTuning}
          trigger={(p) => <IconButton {...p} icon={glyph('speakerWave')} label={t('wt.sound')} size="sm" variant="plain" className={`${styles.btn} ${styles.sound}`} toggled={tuning} />}
        >
          {() => (
            <MenuSlider
              label={t('wt.balance.aria')}
              title={t('wt.balance.title')}
              value={balance}
              onChange={onBalance}
              valueLabel={percent(balance)}
              ends={['film', 'voices']}
              step={0.25}
              marks={BALANCE_MARKS}
              valueText={percent(balance)}
            />
          )}
        </Menu>
        {/* its label says what a press does, so it is no toggle (aria-pressed would say it twice, the other way round) */}
        <IconButton
          icon={glyph(crossed ? 'micSlash' : 'mic')}
          label={micDenied ? t('wt.mic.denied') : micOn ? t('wt.mic.off') : t('wt.mic.on')}
          size="sm"
          variant="plain"
          className={styles.btn}
          // no room to turn it on in (yet, or just now): a press would do nothing
          disabled={link !== 'connected'}
          onClick={onMic}
        />
        <IconButton icon={glyph('smile')} label={t('wt.react')} size="sm" variant="plain" className={styles.btn} toggled={picking} aria-expanded={picking} onClick={() => setPicking((p) => !p)} />
        <IconButton icon={glyph('leave')} label={t('wt.leave')} size="sm" variant="plain" className={`${styles.btn} ${styles.leave}`} onClick={onLeave} />
      </div>
      {picking && (
        <div className={`${styles.reactions} glass`} role="group" aria-label={t('wt.react')}>
          {REACTIONS.map((e) => (
            <IconButton
              key={e}
              icon={<span className={styles.emoji}>{e}</span>}
              label={t('wt.react.send', { emoji: e })}
              size="sm"
              variant="plain"
              className={styles.btn}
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
