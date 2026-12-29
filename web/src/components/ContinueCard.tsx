// A «Продолжить» card as the TV apps draw «Continue Watching»: the art fills
// the card (a little taller than 16:9), the title's logo (else its words)
// over a dark scrim at the bottom, under it one line — ▶, a short bar while
// under way, «С1 Э2 · 48 мин» (a film: «2 ч 11 мин», what is left of one
// under way) — and at its end the card's «•••»: resume, the episode's and the
// show's pages, the mark. No words under the card.
import { memo, useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { imageSrcSet, imageUrl, setWatched } from '../api/client'
import type { Card as CardData } from '../api/types'
import { useT } from '../i18n'
import { humanMinutes } from '../player/timeline'
import { IconButton } from '../ui/IconButton'
import { Menu, MenuItem, MenuSeparator } from '../ui/Menu'
import { useCardLink } from './Card'
import { episodeCode } from './episodes/episodeText'
import { Icon } from './Icon'
import styles from './ContinueCard.module.css'

/** The film's or the show's title: an episode's card names its show before « · » of its subtitle. */
export function continueTitle(c: CardData): string {
  if (c.kind !== 'episode') return c.title
  const at = c.subtitle.lastIndexOf(' · ')
  return at > 0 ? c.subtitle.slice(0, at) : c.title
}

/** «С1 Э2» (an older server's card without the numbers: its subtitle's «Сезон 1, серия 2»); '' for a film. */
function continueCode(c: CardData): string {
  if (c.episode && (c.kind === 'episode' || c.tmdbKind === 'series')) return episodeCode({ seasonNo: c.season ?? 0, episodeNo: c.episode })
  if (c.kind !== 'episode') return ''
  const at = c.subtitle.lastIndexOf(' · ')
  return at >= 0 ? c.subtitle.slice(at + 3) : ''
}

/** Under way: started and not finished. */
const underWay = (c: CardData) => !c.watched && c.progress > 0 && c.progress < 1

/** «С1 Э2 · 48 мин», «2 ч 11 мин» (what is left of one under way); a member's card of a Family starts with their name. */
export function continueMeta(c: CardData): string {
  const dur = c.durationSec ?? 0
  const left = dur > 0 ? (underWay(c) ? dur * (1 - c.progress) : dur) : 0
  const time = left > 0 ? humanMinutes(Math.max(1, left / 60)) : ''
  return [c.viewer?.name ?? '', continueCode(c), time].filter(Boolean).join(' · ')
}

/** The library's own films and episodes: the menu offers the mark (not a member's place, nor a title off the library). */
const ownTitle = (c: CardData) => c.id > 0 && c.onServer && (c.kind === 'movie' || c.kind === 'episode') && !c.viewer

export interface ContinueCardProps {
  card: CardData
  priority?: boolean
  /** A mark changed what «Продолжить» holds: Home asks again. */
  onChanged?: () => void
}

export const ContinueCard = memo(function ContinueCard({ card, priority = false, onChanged }: ContinueCardProps) {
  const t = useT()
  const navigate = useNavigate()
  const { href, onClick, resume } = useCardLink(card)
  // the show's or the film's own picture (the TV app's key art), as the web's wide cards always had
  const art = card.backdrop || card.thumb || card.poster
  const src = imageUrl(art, 480)
  const [failed, setFailed] = useState(false)
  const [logoFailed, setLogoFailed] = useState(false)
  const logo = !logoFailed ? imageUrl(card.logo) : undefined
  const title = continueTitle(card)
  const meta = continueMeta(card)
  const pct = Math.round(Math.min(Math.max(card.progress || 0, 0), 1) * 100)
  const [busy, setBusy] = useState(false)

  const markWatched = () => {
    setBusy(true)
    setWatched(card.id, true)
      .then(() => onChanged?.())
      .catch(() => undefined) // the card stays; the next refresh tells
      .finally(() => setBusy(false))
  }

  const body = (
    <div className={styles.media}>
      {src && !failed ? (
        <img
          src={src}
          srcSet={imageSrcSet(art, 160, 1280)}
          sizes="(max-width: 699px) 62vw, (max-width: 1099px) 30vw, 24vw"
          alt=""
          className={card.watched ? styles.dim : undefined}
          loading={priority ? 'eager' : 'lazy'}
          decoding="async"
          draggable={false}
          onError={() => setFailed(true)}
        />
      ) : (
        <span className={styles.fallback} aria-hidden />
      )}
      <span className={styles.scrim} aria-hidden />
      <span className={styles.words}>
        {logo ? (
          <img
            className={styles.logo}
            src={logo}
            alt={title}
            loading={priority ? 'eager' : 'lazy'}
            decoding="async"
            draggable={false}
            onError={() => setLogoFailed(true)}
          />
        ) : (
          <span className={styles.title}>{title}</span>
        )}
        <span className={styles.line}>
          <Icon name="play" size={10} className={styles.play} />
          {underWay(card) && (
            <span className={styles.bar} role="progressbar" aria-label={t('comp.card.watched')} aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct}>
              <span className={styles.fill} style={{ width: `${pct}%` }} />
            </span>
          )}
          {meta && <span className={styles.meta}>{meta}</span>}
        </span>
      </span>
    </div>
  )

  return (
    <div className={styles.card} data-testid="continue-card">
      {href === null ? (
        <div className={styles.link} role="group" aria-label={[title, meta].filter(Boolean).join(' · ')}>
          {body}
        </div>
      ) : (
        <Link to={href} className={styles.link} onClick={onClick} aria-label={[title, meta].filter(Boolean).join(' · ')}>
          {body}
        </Link>
      )}
      <div className={styles.more}>
        <Menu
          label={t('comp.card.actions', { title })}
          placement="top-end"
          pickList={false}
          trigger={(p) => (
            <IconButton {...p} size="md" variant="plain" icon="ellipsis" label={t('comp.card.actions', { title })} className={styles.moreButton} />
          )}
        >
          {(close) => (
            <>
              {card.id > 0 && (card.kind === 'movie' || card.kind === 'episode') && (
                <MenuItem
                  label={t('common.resume')}
                  icon={<Icon name="play" size={16} />}
                  onSelect={() => {
                    close()
                    // a member's card plays from the member's place, as its click does
                    if (resume) resume()
                    else navigate(`/watch/${card.id}`)
                  }}
                />
              )}
              {href && (
                <MenuItem
                  label={card.kind === 'episode' ? t('comp.card.goToEpisode') : t('comp.hero.details')}
                  icon={<Icon name="info" size={16} />}
                  onSelect={() => {
                    close()
                    navigate(href)
                  }}
                />
              )}
              {card.kind === 'episode' && (card.seriesId ?? 0) > 0 && (
                <MenuItem
                  label={t('comp.card.goToShow')}
                  icon={<Icon name="info" size={16} />}
                  onSelect={() => {
                    close()
                    navigate(`/item/${card.seriesId}`)
                  }}
                />
              )}
              {ownTitle(card) && (
                <>
                  <MenuSeparator />
                  <MenuItem
                    label={t('comp.action.markWatched')}
                    icon={<Icon name="checkCircle" size={16} />}
                    disabled={busy}
                    onSelect={() => {
                      close()
                      markWatched()
                    }}
                  />
                </>
              )}
            </>
          )}
        </Menu>
      </div>
    </div>
  )
})
