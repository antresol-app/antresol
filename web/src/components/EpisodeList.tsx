// Seasons and episodes of a series: a season switcher and a horizontal row of
// 16:9 episode tiles with progress. The rail (EpisodeRail) and the tile
// (EpisodeTile) are the episode guide's too (episodes/EpisodeGuide); the list
// of the server's own files is here. Choosing an episode starts playing it.
// A watched episode is dimmed with the eye, as a card is.
import { useEffect, useRef, useState, type ButtonHTMLAttributes, type ReactNode } from 'react'
import { imageSrcSet, imageUrl } from '../api/client'
import type { Episode, FamilyMember, PendingState, Season } from '../api/types'
import { humanMinutes } from '../player/timeline'
import { useT } from '../i18n'
import { episodesCount, episodeTitle, seasonLabel } from './episodes/episodeText'
import { TileFaces, tileFacesLabel } from './FamilyProgress'
import { Icon, type IconName } from './Icon'
import { PendingOverlay } from './PendingOverlay'
import { WatchedMark, dimClass } from './WatchedMark'
import { Rail } from './Rail'
import { Badge } from '../ui/Badge'
import { SegmentedControl } from '../ui/SegmentedControl'
import { IconButton } from '../ui/IconButton'
import { Spinner } from '../ui/Spinner'
import styles from './EpisodeList.module.css'

export interface EpisodeRailProps {
  /** Over the seasons (the guide's «Вид»). */
  lead?: ReactNode
  seasons: { value: string; label: string }[]
  /** The season on screen: one of `seasons`. */
  season: string
  onSeason: (value: string) => void
  /** How many episodes it has. */
  count: number
  /** Its EpisodeTiles. */
  children: ReactNode
}

/** The season switcher over one season's row of tiles. */
export function EpisodeRail({ lead, seasons, season, onSeason, count, children }: EpisodeRailProps) {
  const t = useT()
  const rowRef = useRef<HTMLUListElement>(null)
  const name = seasons.find((s) => s.value === season)?.label ?? ''

  // Bring the next episode into view inside the row; a season without one starts at its first.
  useEffect(() => {
    const row = rowRef.current
    if (!row) return
    const el = row.querySelector<HTMLElement>('[data-next="true"]')
    row.scrollLeft = el ? Math.max(0, el.offsetLeft - row.offsetLeft - 40) : 0
  }, [season])

  return (
    <section className={styles.section} aria-label={t('comp.episode.episodes')}>
      {lead && <div className={styles.lead}>{lead}</div>}
      <div className={styles.header}>
        {seasons.length > 1 ? (
          <SegmentedControl label={t('common.kind.season')} segments={seasons} value={season} onChange={onSeason} row align="start" />
        ) : (
          <h2 className={styles.heading}>{name}</h2>
        )}
        <span className={styles.count}>{episodesCount(count)}</span>
      </div>
      <Rail listRef={rowRef} label={name}>
        {children}
      </Rail>
    </section>
  )
}

export interface EpisodeTileProps {
  /** Shown on the neutral tile of an episode without a picture. */
  number: number
  /** «Серия 3», «Спецвыпуск 1». */
  eyebrow: string
  /** Beside it, quieter: TMDB's own number in an anime's released view. */
  aside?: string
  /** The one to watch next. */
  next?: boolean
  /** Out since the profile last looked: «новое». */
  fresh?: boolean
  title: string
  overview?: string
  /** The last line: its length, what is left of it, its date, its download. */
  meta?: string
  still?: string
  watched?: boolean
  /** 0..1 of one under way. */
  progress?: number
  /** Nothing to play it from: the tile steps back. */
  muted?: boolean
  /** Said to a screen reader only (an inert tile has no name of its own). */
  note?: string
  /** On its way to the library. */
  pending?: PendingState
  /** It is being started. */
  busy?: boolean
  family?: FamilyMember[]
  /** The tile's name as a button. */
  label: string
  /** Absent: the tile does nothing. */
  onPlay?: () => void
  /** A long press and a right click (useLongPress). */
  press?: ButtonHTMLAttributes<HTMLButtonElement>
  /** The round button in the corner of the picture. */
  action?: { icon: IconName; label: string; tooltip?: string; onClick: () => void }
}

/** One episode of a rail: a cell of its list. */
export function EpisodeTile({ number, eyebrow, aside, next, fresh, title, overview, meta, still, watched, progress = 0, muted, note, pending, busy, family = [], label, onPlay, press, action }: EpisodeTileProps) {
  const t = useT()
  const src = imageUrl(still, 640)
  const [failed, setFailed] = useState<string>()
  const pct = Math.round(Math.min(Math.max(progress, 0), 1) * 100)
  const dim = watched && !pending ? dimClass : undefined
  const body = (
    <>
      <div className={styles.media}>
        {src && failed !== src ? (
          <img
            src={src}
            srcSet={imageSrcSet(still, 320, 960)}
            sizes="(max-width: 699px) 80vw, 30vw"
            alt=""
            className={dim}
            loading="lazy"
            decoding="async"
            draggable={false}
            onError={() => setFailed(src)}
          />
        ) : (
          <span className={[styles.fallback, dim].filter(Boolean).join(' ')} aria-hidden>
            <span className={styles.fallbackNo}>{number}</span>
          </span>
        )}
        {onPlay && !pending && (!muted || busy) && (
          <span className={styles.playGlyph} aria-hidden>
            {busy ? <Spinner size="md" /> : <Icon name="play" size={22} />}
          </span>
        )}
        {pending && <PendingOverlay pending={pending} />}
        {watched && !pending && <WatchedMark label={t('comp.card.watched')} className={styles.watched} />}
        <TileFaces members={family} className={styles.faces} />
        {pct > 0 && pct < 100 && !watched && !pending && (
          <div className={styles.progress} aria-hidden>
            <div style={{ width: `${pct}%` }} />
          </div>
        )}
      </div>
      <div className={styles.text}>
        <span className={styles.eyebrow}>
          {eyebrow}
          {aside && <span className={styles.aside}>{aside}</span>}
          {next && <span className={styles.next}>{t('comp.episode.next')}</span>}
          {fresh && (
            <Badge tone="accent" round className={styles.fresh}>
              {t('episodes.new')}
            </Badge>
          )}
        </span>
        <span className={styles.title}>{title}</span>
        {overview && <span className={styles.overview}>{overview}</span>}
        {meta && <span className={styles.runtime}>{meta}</span>}
        {note && !onPlay && <span className="visually-hidden">{note}</span>}
      </div>
    </>
  )
  const cls = [styles.tile, muted || pending ? styles.muted : ''].filter(Boolean).join(' ')
  return (
    <li className={styles.cell} data-next={next || undefined}>
      {onPlay ? (
        <button type="button" className={cls} onClick={onPlay} aria-label={label} aria-busy={busy || undefined} {...press}>
          {body}
        </button>
      ) : (
        <div className={cls}>{body}</div>
      )}
      {action && (
        <IconButton
          icon={action.icon}
          size="xs"
          material="clear"
          className={styles.corner}
          label={action.label}
          tooltip={action.tooltip}
          onClick={action.onClick}
        />
      )}
    </li>
  )
}

export interface EpisodeListProps {
  seasons: Season[]
  /** Season shown first (the one with the next episode). */
  initialSeason?: number
  nextId?: number
  /** The series' own artwork: an episode that only borrows it gets a neutral tile instead. */
  seriesArt?: { poster?: string; backdrop?: string }
  onPlay: (e: Episode) => void
  /** «На это устройство» for one episode; no button without it. */
  onDownload?: (e: Episode) => void
  /** «Семья»: who of the other profiles is on which episode (their faces on its tile). */
  family?: FamilyMember[]
}

function stillOf(ep: Episode, series?: { poster?: string; backdrop?: string }): string | undefined {
  // the episode's own picture (its still, else a frame of its video)
  if (ep.thumb) return ep.thumb
  // an older server: TMDB stills are stored as the episode's poster; the API
  // fills missing art from the series, and the same series picture on every
  // tile says nothing.
  if (ep.poster && ep.poster !== series?.poster) return ep.poster
  if (ep.backdrop && ep.backdrop !== series?.backdrop) return ep.backdrop
  return undefined
}

export function EpisodeList({ seasons, initialSeason, nextId, seriesArt, onPlay, onDownload, family }: EpisodeListProps) {
  const t = useT()
  const sorted = [...seasons].sort((a, b) => (a.number === 0 ? 1 : b.number === 0 ? -1 : a.number - b.number))
  const first = sorted.find((s) => s.number === initialSeason) ?? sorted[0]
  const [season, setSeason] = useState(first ? String(first.id) : '')
  const current = sorted.find((s) => String(s.id) === season) ?? first

  if (!current) return null
  return (
    <EpisodeRail
      seasons={sorted.map((s) => ({ value: String(s.id), label: seasonLabel(s) }))}
      season={String(current.id)}
      onSeason={setSeason}
      count={current.episodes.length}
    >
      {current.episodes.map((e) => {
        const title = episodeTitle(e)
        const faces = family?.filter((m) => m.itemId === e.id && !m.finished) ?? []
        return (
          <EpisodeTile
            key={e.id}
            number={e.episodeNo}
            eyebrow={t(e.seasonNo === 0 ? 'comp.episode.special' : 'comp.episode.number', { n: e.episodeNo })}
            next={e.id === nextId}
            title={title}
            overview={e.overview}
            meta={e.durationMs ? humanMinutes(e.durationMs / 60000) : ''}
            still={stillOf(e, seriesArt)}
            watched={e.watched}
            progress={e.progress}
            family={faces}
            label={`${t('comp.episode.aria', { n: e.episodeNo })}${title !== t('comp.episode.number', { n: e.episodeNo }) ? `, ${title}` : ''}${e.watched ? t('comp.episode.ariaWatched') : ''}${tileFacesLabel(faces)}`}
            onPlay={() => onPlay(e)}
            action={
              onDownload && {
                icon: 'download',
                label: t('comp.episode.toDevice', { n: e.episodeNo }),
                tooltip: t('comp.episode.toDeviceTitle'),
                onClick: () => onDownload(e),
              }
            }
          />
        )
      })}
    </EpisodeRail>
  )
}
