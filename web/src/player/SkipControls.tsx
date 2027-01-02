// The skip pills over the video: «Пропустить пересказ / вступление» while
// playback is inside one (8 s on their own, then with the controls),
// «Следующая серия» at the credits (it fills over 10 s and plays the next
// episode, unless a scene follows the credits; «Смотреть титры» dismisses
// it), «Пропустить титры» at the credits of a last episode or a film. With
// «Пропускать сам» the pill of a recap or intro shows at once and fills over
// 2 s of playing, then the jump happens, with a short note that can take it
// back; pressing it jumps at once, and leaving the segment cancels it. With
// «Пропускать сам · Титры» the credits go on to the next episode the same way,
// in 2 s instead of 10 (the end of a last episode or a film).
import { useEffect, useRef, useState, type MutableRefObject, type ReactNode } from 'react'
import type { PlaySegment } from '../api/types'
import { IconButton } from '../ui/IconButton'
import { MenuHeading, MenuItem, Menu } from '../ui/Menu'
import { Icon } from '../components/Icon'
import { useT } from '../i18n'
import { countdown, creditsToEnd, pillVisible, playedStep, postCreditsScene, segmentAt, AUTO_SKIP_DELAY_SEC, SKIPPED_NOTE_MS, PILL_ALONE_MS } from './skipSegments'
import styles from './SkipControls.module.css'

export interface AutoSkip {
  recap: boolean
  intro: boolean
  /** On to the next episode at the credits (the end of the film when there is none). */
  credits: boolean
}

export interface SkipControlsProps {
  /** usableSegments of the current part. */
  segments: PlaySegment[]
  /** The current part: a new one starts afresh. */
  part: number
  /** Seconds into the part (the segments' clock). */
  time: number
  /** The part's duration, seconds (0: unknown). */
  durationSec: number
  playing: boolean
  controlsShown: boolean
  /** There is a next episode (the last part of this one plays). */
  hasNext: boolean
  /** «Смотреть титры» was chosen (until the next part or file). */
  creditsDismissed: boolean
  onDismissCredits: () => void
  autoSkip: AutoSkip
  /** Seeks to t seconds into the part. */
  onSeek: (t: number) => void
  /** «Следующая серия»; false: refused, this episode plays on and it may be asked again. */
  onNext: () => void | Promise<boolean | void>
  /** The credits run to the end and are skipped: as if the file ended. */
  onEnd: () => void
  /** Set to the action of the pill on screen (Enter/S); null when none shows. */
  actionRef: MutableRefObject<(() => void) | null>
}

export function SkipControls({
  segments,
  part,
  time,
  durationSec,
  playing,
  controlsShown,
  hasNext,
  creditsDismissed,
  onDismissCredits,
  autoSkip,
  onSeek,
  onNext,
  onEnd,
  actionRef,
}: SkipControlsProps) {
  const t = useT()
  const active = segmentAt(segments, time)
  const key = active ? `${part}:${active.kind}:${active.startSec}` : ''
  const [entered, setEntered] = useState<{ key: string; ms: number; at: number } | null>(null)
  const [, rerender] = useState(0)
  const [note, setNote] = useState<{ kind: string; back: number } | null>(null)
  /** Segments skipped by themselves once (by the delay or its pill): never again in this file. */
  const autoDone = useRef(new Set<string>())
  const nexted = useRef(false)

  useEffect(
    () => () => {
      actionRef.current = null
    },
    [actionRef],
  )
  useEffect(() => {
    if (!key) setEntered(null)
    else if (entered?.key !== key) setEntered({ key, ms: Date.now(), at: time })
    // only a change of segment counts
  }, [key])
  // the pill hides 8 s after the segment starts: a render at that moment
  useEffect(() => {
    if (!entered) return
    const id = window.setTimeout(() => rerender((n) => n + 1), Math.max(0, entered.ms + PILL_ALONE_MS - Date.now()) + 20)
    return () => window.clearTimeout(id)
  }, [entered])

  // «Пропускать сам»: this segment is to be skipped, once
  const wanted =
    active &&
    (active.kind === 'recap'
      ? autoSkip.recap
      : active.kind === 'intro'
        ? autoSkip.intro
        : autoSkip.credits && !creditsDismissed && !postCreditsScene(active, durationSec))
  const auto = Boolean(wanted && !autoDone.current.has(key))
  // how much of it has played under its pill, and the last position seen
  const [played, setPlayed] = useState<{ key: string; sec: number; at: number } | null>(null)
  useEffect(() => {
    setPlayed((was) => {
      if (!auto) return null
      if (was?.key !== key) return { key, sec: 0, at: time }
      return { key, sec: was.sec + (playing ? playedStep(was.at, time) : 0), at: time }
    })
    // a pause or a play alone moves nothing
  }, [auto, key, time])
  const waited = auto && played?.key === key ? played.sec : 0
  const due = waited >= AUTO_SKIP_DELAY_SEC
  useEffect(() => {
    if (!due || !active) return
    autoDone.current.add(key)
    if (active.kind !== 'credits') {
      setNote({ kind: active.kind, back: active.startSec })
      onSeek(active.endSec)
    } else if (hasNext) goNext()
    else onEnd()
  }, [due])
  useEffect(() => {
    if (!note) return
    const id = window.setTimeout(() => setNote(null), SKIPPED_NOTE_MS)
    return () => window.clearTimeout(id)
  }, [note])

  const credits = active?.kind === 'credits' ? active : undefined
  const offerNext = Boolean(credits && hasNext && !creditsDismissed)
  const autoplay = offerNext && credits !== undefined && !postCreditsScene(credits, durationSec)
  // asked for, the pill stays full; «Пропускать сам» takes the countdown's place
  const fill = nexted.current ? 1 : auto ? Math.min(1, waited / AUTO_SKIP_DELAY_SEC) : autoplay && entered?.key === key ? countdown(entered.at, time) : 0
  const fillStyle = { ['--fill' as string]: `${Math.round(fill * 1000) / 10}%` }
  const goNext = () => {
    if (nexted.current) return
    nexted.current = true
    void Promise.resolve(onNext()).then((went) => {
      if (went === false) nexted.current = false
    })
  }
  useEffect(() => {
    if (autoplay && fill >= 1) goNext()
  }, [autoplay, fill >= 1])

  const alone = auto || (entered?.key === key && pillVisible(entered.ms, Date.now(), controlsShown))
  // pressed while it fills: at once, and that was this segment's skip
  const byHand = (jump: () => void) => () => {
    if (auto) autoDone.current.add(key)
    jump()
  }
  /** «Пропустить …», filling while it waits to jump by itself. */
  const skipPill = (label: string, press: () => void) => (
    <button type="button" className={`${styles.pill} glass`} onClick={press} title={t('player.skip.keyHint', { label })} style={auto ? fillStyle : undefined} data-countdown={auto || undefined}>
      {auto && <span className={styles.fill} aria-hidden />}
      <span className={styles.label}>
        {label}
        <Icon name="next" size={16} />
      </span>
    </button>
  )
  let action: (() => void) | null = null
  let pill: ReactNode = null
  if (active && (active.kind === 'recap' || active.kind === 'intro') && alone) {
    const end = active.endSec
    action = byHand(() => onSeek(end))
    pill = skipPill(active.kind === 'recap' ? t('player.skip.recap') : t('player.skip.intro'), action)
  } else if (credits && offerNext) {
    const label = t('player.skip.next')
    action = byHand(goNext)
    pill = (
      <div className={styles.row}>
        <button type="button" className={`${styles.pill} glass`} onClick={onDismissCredits}>
          {t('player.skip.watchCredits')}
        </button>
        <button
          type="button"
          className={`${styles.pill} ${styles.primary} glass-strong`}
          onClick={action}
          title={t('player.skip.keyHint', { label })}
          style={fillStyle}
          data-countdown={autoplay || undefined}
        >
          <span className={styles.fill} aria-hidden />
          <span className={styles.label}>
            <Icon name="play" size={14} />
            {label}
          </span>
        </button>
      </div>
    )
  } else if (credits && !hasNext && alone) {
    const end = credits.endSec
    action = byHand(() => (creditsToEnd(credits, durationSec) ? onEnd() : onSeek(end)))
    pill = skipPill(t('player.skip.credits'), action)
  }
  // the note of an automatic skip stays beside the next pill (the pill takes the keys)
  let noteBox: ReactNode = null
  if (note) {
    const undo = () => {
      onSeek(note.back)
      setNote(null)
    }
    action ??= undo
    noteBox = (
      <div className={`${styles.note} glass`} role="status">
        <span>{note.kind === 'recap' ? t('player.skip.recapSkipped') : t('player.skip.introSkipped')}</span>
        <button type="button" className={styles.noteUndo} onClick={undo}>
          {t('player.skip.undo')}
        </button>
      </div>
    )
  }
  actionRef.current = action
  return noteBox || pill ? (
    <div className={styles.box}>
      {noteBox}
      {pill}
    </div>
  ) : null
}

export interface SkipMenuProps {
  /** The kinds this file has (the menu shows for those). */
  kinds: { recap: boolean; intro: boolean; credits: boolean }
  value: AutoSkip
  onChange: (v: AutoSkip) => void
  onOpenChange?: (open: boolean) => void
}

/** «Пропускать сам»: пересказ / вступление / титры — the profile's, on every device. */
export function SkipMenu({ kinds, value, onChange, onOpenChange }: SkipMenuProps) {
  const t = useT()
  if (!kinds.recap && !kinds.intro && !kinds.credits) return null
  const label = t('player.skip.auto')
  return (
    <Menu
      label={label}
      placement="top-end"
      className={styles.menu}
      onOpenChange={onOpenChange}
      trigger={(p) => (
        <IconButton {...p} icon="next" label={label} size="sm" material="clear" />
      )}
    >
      {() => (
        <div role="group" aria-label={label}>
          <MenuHeading>{label}</MenuHeading>
          <MenuItem label={t('player.skip.autoRecap')} checked={value.recap} onSelect={() => onChange({ ...value, recap: !value.recap })} />
          <MenuItem label={t('player.skip.autoIntro')} checked={value.intro} onSelect={() => onChange({ ...value, intro: !value.intro })} />
          <MenuItem label={t('player.skip.autoCredits')} checked={value.credits} onSelect={() => onChange({ ...value, credits: !value.credits })} />
        </div>
      )}
    </Menu>
  )
}
