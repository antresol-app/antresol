// «Семья»: where the other profiles are in this title, under the action bar.
// Folded it is one quiet line: their avatars, each in a progress ring (a
// check when finished), and who is where. Unfolded it lists everyone with
// «С2 Э5 · 34 мин», «стр. 120 из 300» or «Глава 7 · 42 %», when, and a
// button that continues from their place — written to this profile's own
// progress (the server copies it: POST /api/progress/{id}/adopt), never
// theirs. Nothing is shown when nobody else has progress (or for a kid:
// the server lists nobody).
import { useEffect, useId, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { adoptProgress, adoptTitle, errorText, getFamily, getTitleFamily } from '../api/client'
import type { BookChapter, FamilyMember } from '../api/types'
import { chapterIndexAt } from '../player/audio/audiobook'
import { clock, humanMinutes } from '../player/timeline'
import { ago } from '../state/format'
import { t as tr, useT } from '../i18n'
import { Avatar } from './Avatar'
import { useIsCompact } from '../state/useMediaQuery'
import { Button } from '../ui/Button'
import { Menu, type TriggerProps } from '../ui/Menu'
import { Icon } from './Icon'
import styles from './FamilyProgress.module.css'

/** What the page is: the labels and the jump depend on it. */
export type FamilyKind = 'movie' | 'episode' | 'series' | 'book' | 'audiobook' | 'comic'

/** The other profiles' places in item `id` (none while loading, on an error or when `enabled` is false). */
export function useFamily(id: number, enabled = true): FamilyMember[] {
  const [members, setMembers] = useState<FamilyMember[]>([])
  useEffect(() => {
    setMembers([])
    if (!enabled || !(id > 0)) return
    const ac = new AbortController()
    getFamily(id, ac.signal)
      .then((m) => !ac.signal.aborted && setMembers(Array.isArray(m) ? m : []))
      .catch(() => {}) // the page works without it
    return () => ac.abort()
  }, [id, enabled])
  return members
}

const pct = (f: number) => Math.round(Math.min(1, Math.max(0, f)) * 100)
const minutes = (ms: number) => humanMinutes(ms / 60_000)

/** «С2 Э5», «Спецвыпуск 1». */
function code(m: FamilyMember): string {
  return m.season === 0 ? tr('comp.episode.special', { n: m.episode ?? 0 }) : tr('comp.episode.code', { season: m.season ?? 0, episode: m.episode ?? 0 })
}

/** «Том 3» (or the volume's own title). */
function volume(m: FamilyMember): string {
  return m.volume ? tr('comp.family.volume', { n: m.volume }) : (m.title ?? '')
}

/** The ring: a series' or comic's share done, else the item's. */
export function ringOf(m: FamilyMember): number {
  if (m.finished) return 1
  if (m.total && m.total > 0) return Math.min(1, (m.done ?? 0) / m.total)
  return Math.min(1, Math.max(0, m.fraction))
}

/** Where m is: «С2 Э5 · 34 мин», «стр. 120 из 300», «Глава 7 · 42 %», «Просмотрено». */
export function placeOf(kind: FamilyKind, m: FamilyMember, chapters: BookChapter[] = []): string {
  if (m.finished) {
    if (kind === 'series') return tr('comp.family.allWatched')
    if (kind === 'book' || kind === 'comic') return tr('comp.family.read')
    if (kind === 'audiobook') return tr('comp.family.heard')
    return tr('comp.family.watched')
  }
  const page = m.page ? (m.pages ? tr('comp.family.pageOf', { n: m.page, of: m.pages }) : tr('comp.family.page', { n: m.page })) : ''
  switch (kind) {
    case 'series':
      if (m.next) return tr('comp.family.next', { code: code(m) })
      return [code(m), minutes(m.positionMs)].filter(Boolean).join(' · ')
    case 'movie':
    case 'episode':
      return m.durationMs > 0 ? tr('comp.family.timeOf', { time: minutes(m.positionMs) || clock(m.positionMs / 1000), of: minutes(m.durationMs) }) : minutes(m.positionMs)
    case 'audiobook': {
      const p = tr('comp.family.percent', { n: pct(m.fraction) })
      return chapters.length > 0 ? `${tr('comp.family.chapter', { n: chapterIndexAt(chapters, m.positionMs) + 1 })} · ${p}` : p
    }
    case 'comic':
      if (m.next) return tr('comp.family.next', { code: volume(m) })
      return [volume(m), page].filter(Boolean).join(' · ')
    case 'book':
      return page || tr('comp.family.percent', { n: pct(m.fraction) })
  }
}

/** The jump button's label, or '' when there is nothing to continue (finished). */
export function jumpLabel(kind: FamilyKind, m: FamilyMember): string {
  if (m.finished) return ''
  const at = clock(m.positionMs / 1000)
  switch (kind) {
    case 'series':
      return m.next || m.positionMs <= 0 ? tr('comp.family.watchEpisode', { code: code(m) }) : tr('comp.family.watchEpisodeAt', { code: code(m), time: at })
    case 'movie':
    case 'episode':
      return m.positionMs > 0 ? tr('comp.family.watchAt', { time: at }) : ''
    case 'audiobook':
      return m.positionMs > 0 ? tr('comp.family.listenAt', { time: at }) : ''
    case 'comic':
      if (m.next) return tr('comp.family.readVolume', { volume: volume(m) })
      return m.page ? tr('comp.family.readPage', { n: m.page }) : tr('comp.family.readVolume', { volume: volume(m) })
    case 'book':
      return m.page ? tr('comp.family.readPage', { n: m.page }) : m.locator ? tr('comp.family.readAt', { n: pct(m.fraction) }) : ''
  }
}

/** Whether jumping to m first takes m's position as this profile's own (a next episode or volume just starts). */
export const adopts = (m: FamilyMember) => !m.finished && !m.next && (m.positionMs > 0 || !!m.locator)

/**
 * Continues from m's place: the server copies m's position into this
 * profile's progress, then `open` starts the player or reader there.
 */
export async function jumpTo(m: FamilyMember, open: (m: FamilyMember) => void | Promise<void>): Promise<void> {
  if (adopts(m)) await adoptProgress(m.itemId, m.userId)
  await open(m)
}

/** An avatar inside its progress ring; a check badge when finished. */
export function RingAvatar({ m, size = 36 }: { m: Pick<FamilyMember, 'name' | 'avatar' | 'photo' | 'finished'> & { ring: number }; size?: number }) {
  const stroke = size >= 36 ? 2.5 : 2
  const box = size + 2 * (stroke + 2)
  const r = (box - stroke) / 2
  const len = 2 * Math.PI * r
  return (
    <span className={styles.ring} style={{ width: box, height: box }}>
      <svg width={box} height={box} viewBox={`0 0 ${box} ${box}`} aria-hidden>
        <circle className={styles.track} cx={box / 2} cy={box / 2} r={r} strokeWidth={stroke} />
        {m.ring > 0 && (
          <circle
            className={m.finished ? styles.full : styles.arc}
            cx={box / 2}
            cy={box / 2}
            r={r}
            strokeWidth={stroke}
            strokeDasharray={`${len * m.ring} ${len}`}
            transform={`rotate(-90 ${box / 2} ${box / 2})`}
          />
        )}
      </svg>
      <Avatar name={m.name} avatar={m.avatar} photo={m.photo} size={size} className={styles.face} />
      {m.finished && (
        <span className={styles.check} aria-hidden>
          <Icon name="check" size={Math.round(size * 0.3)} strokeWidth={3} />
        </span>
      )}
    </span>
  )
}

export interface FamilyProgressProps {
  members: FamilyMember[]
  kind: FamilyKind
  /** An audiobook's chapters («Глава 7»). */
  chapters?: BookChapter[]
  /** Opens the player or reader at m's place (after it became this profile's position). */
  onOpen: (m: FamilyMember) => void | Promise<void>
}

/** How many faces the folded line shows before «+N». */
const FACES = 4

export function FamilyProgress({ members, kind, chapters, onOpen }: FamilyProgressProps) {
  const t = useT()
  const id = useId()
  const compact = useIsCompact()
  // a phone's fold opens in place (an accordion); a wide window's is a Menu
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState<number | null>(null)
  const [error, setError] = useState('')
  const foldRef = useRef<HTMLButtonElement>(null)

  if (members.length === 0) return null

  const first = members[0]!
  const more = members.length - 1
  const summary = `${first.name} · ${placeOf(kind, first, chapters)}`

  const jump = (m: FamilyMember) => {
    setBusy(m.userId)
    setError('')
    jumpTo(m, onOpen)
      .catch(() => setError(t('comp.action.failed')))
      .finally(() => setBusy(null))
  }

  const fold = (p: Partial<TriggerProps>, expanded: boolean) => (
    <button type="button" className={styles.fold} {...p}>
      <span className={styles.faces} aria-hidden>
        {members.slice(0, FACES).map((m) => (
          <RingAvatar key={m.userId} m={{ ...m, ring: ringOf(m) }} size={28} />
        ))}
        {members.length > FACES && <span className={styles.extra}>+{members.length - FACES}</span>}
      </span>
      <span className={styles.foldText}>
        <span className={styles.label}>{t('comp.family.title')}</span>
        <span className={styles.summary}>
          {summary}
          {more > 0 && <span className={styles.more}>{t('comp.family.andMore', { count: more })}</span>}
        </span>
      </span>
      <Icon name="chevronDown" size={16} strokeWidth={2.4} className={[styles.chevron, expanded ? styles.up : ''].join(' ')} />
    </button>
  )

  // in the Menu the rows are its items: the jump button is a menuitem (the list around it is only layout);
  // with nothing to continue (everyone finished) the panel takes the focus itself, so Escape still folds it
  const actionable = members.some((m) => jumpLabel(kind, m) !== '')
  const panel = (inMenu: boolean) => (
    <div className={styles.body} tabIndex={inMenu && !actionable ? -1 : undefined} ref={inMenu && !actionable ? (el) => el?.focus({ preventScroll: true }) : undefined}>
      <ul className={styles.list} role={inMenu ? 'none' : undefined}>
        {members.map((m) => {
          const label = jumpLabel(kind, m)
          return (
            <li key={m.userId} className={styles.row} role={inMenu ? 'none' : undefined}>
              <RingAvatar m={{ ...m, ring: ringOf(m) }} size={36} />
              <span className={styles.who}>
                <span className={styles.name}>{m.ownerName ? `${m.name} · ${m.ownerName}` : m.name}</span>
                <span className={styles.place}>
                  {placeOf(kind, m, chapters)}
                  <span className={styles.when}> · {ago(m.updatedAt)}</span>
                </span>
              </span>
              {label && (
                <Button
                  size="small"
                  variant="secondary"
                  icon={kind === 'book' || kind === 'comic' ? 'book' : 'play'}
                  loading={busy === m.userId}
                  disabled={busy !== null && busy !== m.userId}
                  {...(inMenu ? { role: 'menuitem', tabIndex: -1 } : {})}
                  aria-label={t('comp.family.jumpAria', { action: label, name: m.name })}
                  onClick={() => jump(m)}
                >
                  {label}
                </Button>
              )}
            </li>
          )
        })}
      </ul>
      <p className={styles.note}>{error ? <span role="alert">{error}</span> : t('comp.family.note')}</p>
    </div>
  )

  return (
    <section
      className={styles.family}
      aria-label={t('comp.family.title')}
      // the in-place list folds with Escape (a keyboard on a tablet), as the Menu does
      onKeyDown={compact && open ? (e) => e.key === 'Escape' && (setOpen(false), foldRef.current?.focus()) : undefined}
    >
      {compact ? (
        <>
          {fold(
            {
              ref: foldRef,
              'aria-expanded': open,
              'aria-controls': `${id}-list`,
              onClick: () => {
                foldRef.current?.focus({ preventScroll: true }) // Safari does not focus a clicked button: Escape would not reach the section
                setOpen((v) => !v)
              },
            },
            open,
          )}
          {open && (
            <div id={`${id}-list`} className={[styles.panel, 'glass-strong'].join(' ')} data-family-panel>
              {panel(false)}
            </div>
          )}
        </>
      ) : (
        <Menu
          label={t('comp.family.title')}
          placement="bottom-start"
          pickList={false}
          focusItem={actionable}
          className={styles.menu}
          trigger={(tp) => fold(tp, tp['aria-expanded'])}
        >
          {() => panel(true)}
        </Menu>
      )}
    </section>
  )
}

/** «, здесь семья: Мама, Папа»: the faces of an episode tile, for its label (the faces themselves are hidden). */
export const tileFacesLabel = (members: FamilyMember[]) =>
  members.length === 0 ? '' : tr('comp.family.tileAria', { names: members.map((m) => m.name).join(', ') })

/** Who of the family is on an episode: small faces for its tile (EpisodeList; its label names them, tileFacesLabel). */
export function TileFaces({ members, className }: { members: FamilyMember[]; className?: string }) {
  if (members.length === 0) return null
  return (
    <span className={[styles.tileFaces, className].filter(Boolean).join(' ')} title={members.map((m) => m.name).join(', ')} aria-hidden>
      {members.slice(0, 3).map((m) => (
        <Avatar key={m.userId} name={m.name} avatar={m.avatar} photo={m.photo} size={20} className={styles.face} />
      ))}
    </span>
  )
}

/** The kinds of a title outside the library. */
export type TitleKind = 'movie' | 'series'

/** The other profiles' places in a TMDB title outside the library, in the addons' copies (none while loading, on an error or when `enabled` is false). */
export function useTitleFamily(kind: TitleKind, tmdbId: number, enabled = true): FamilyMember[] {
  const [members, setMembers] = useState<FamilyMember[]>([])
  useEffect(() => {
    setMembers([])
    if (!enabled || !(tmdbId > 0)) return
    const ac = new AbortController()
    getTitleFamily(kind, tmdbId, ac.signal)
      .then((m) => !ac.signal.aborted && setMembers(Array.isArray(m) ? m : []))
      .catch(() => {}) // the page works without it
    return () => ac.abort()
  }, [kind, tmdbId, enabled])
  return members
}

/** Whether there is a place of m to continue from: started, not finished, not just the next episode, and an addon that has it. */
export const continuableHere = (m: FamilyMember) => !m.finished && !m.next && m.positionMs > 0 && Boolean(m.addonId)

/** Where m stopped: «0:43», a series': «С1 Э2 · 0:43». */
export function stoppedPlace(kind: TitleKind, m: FamilyMember): string {
  const at = clock(m.positionMs / 1000)
  return kind === 'series' ? `${code(m)} · ${at}` : at
}

/** The addon's page that plays a title from m's place. */
export const titlePlayPath = (kind: TitleKind, tmdbId: number, m: FamilyMember) =>
  `/addons/${encodeURIComponent(m.addonId ?? '')}/play/${kind}/${tmdbId}?s=${m.season ?? 0}&e=${m.episode ?? 0}&t=${Math.floor(m.positionMs / 1000)}`

/**
 * «Семья» on the page of a title outside the library: a quiet line for each
 * profile that stopped there, «Анна: 0:43 — продолжить отсюда». Pressing it
 * has the server copy their place into this profile's own history (the
 * addon does; theirs is never written), then opens the addon's player there.
 * Nothing is shown when nobody can be continued from.
 */
export function TitleFamily({ kind, tmdbId, members }: { kind: TitleKind; tmdbId: number; members: FamilyMember[] }) {
  const t = useT()
  const navigate = useNavigate()
  const [busy, setBusy] = useState<number | null>(null)
  const [error, setError] = useState('')
  const rows = members.filter(continuableHere)
  if (rows.length === 0) return null

  const jump = (m: FamilyMember) => {
    setBusy(m.userId)
    setError('')
    adoptTitle(kind, tmdbId, m.userId, m.addonId!)
      .then(() => navigate(titlePlayPath(kind, tmdbId, m)))
      .catch((e: unknown) => {
        setError(errorText(e, t('comp.action.failed')))
        setBusy(null)
      })
  }

  return (
    <section className={styles.titleFamily} aria-label={t('comp.family.title')}>
      {rows.map((m) => (
        <div key={m.userId} className={styles.titleRow}>
          <RingAvatar m={{ ...m, ring: ringOf(m) }} size={28} />
          <Button size="small" variant="secondary" icon="play" loading={busy === m.userId} disabled={busy !== null && busy !== m.userId} onClick={() => jump(m)}>
            {t('comp.family.stoppedAt', { name: m.name, time: stoppedPlace(kind, m) })}
          </Button>
        </div>
      ))}
      {error && (
        <p className={styles.note} role="alert">
          {error}
        </p>
      )}
    </section>
  )
}
