// The counts addons put beside the navigation (their `navBadges`): each in
// its own boundary, so a count that throws takes only its badge away.
// Hidden at 0, `99+` above 99; the label is the addon's string taking {count}.
// With the addon's `useProgress` (0..1) the glyph sits inside a progress ring
// (ui/StatusRing's ProgressRing: the arc runs clockwise from 12 o'clock); null
// or none: the plain glyph. A badge with a `useProgress` keeps one glyph box
// (the ring's, --icon-lg) whichever it draws, so the pill neither grows nor
// moves its count when the ring comes and goes. A `useProgress` that throws
// costs the ring only.
import { Link } from 'react-router'
import { AddonBoundary, resolveAddonPath, useAddonLabel, useAddonSlot } from '../addons/slots'
import type { Contribution } from '../addons/registry'
import { useT } from '../i18n'
import { ICON_GLYPH } from '../ui/IconButton'
import { percent, ProgressRing } from '../ui/StatusRing'
import { Icon, type IconName } from './Icon'
import styles from './NavBadges.module.css'

type Entry = Contribution<'navBadges'>

/** The plain glyph (--icon-md) and the box that holds it or the ring (--icon-lg, the box's width in CSS). */
const GLYPH = ICON_GLYPH.md
const RING = ICON_GLYPH.lg
/** The ring's arc and the arrow inside it: a ring of 24 takes 2.4 and a 14 px arrow (--icon-xs's 16 crowds it); no token. */
const RING_STROKE = 2.4
const RING_GLYPH = 14

/** A glyph that is an arrow in a circle is drawn as the bare arrow inside the ring: the ring is its circle. */
const BARE: Partial<Record<IconName, IconName>> = { download: 'arrowDown' }

const noProgress = (): null => null

/**
 * The glyph of a badge with a progress, in its one box: the ring round it at a
 * progress of 0..1, the plain glyph when there is none (null, or no number).
 * Drawn alone in the palette gallery too.
 */
export function BadgeGlyph({ icon, progress }: { icon: IconName; progress: number | null | undefined }) {
  const t = useT()
  if (typeof progress !== 'number' || !Number.isFinite(progress))
    return (
      <span className={styles.glyph}>
        <Icon name={icon} size={GLYPH} />
      </span>
    )
  return (
    <span className={styles.glyph}>
      <Icon name={BARE[icon] ?? icon} size={RING_GLYPH} strokeWidth={RING_STROKE} />
      <ProgressRing diameter={RING} stroke={RING_STROKE} track="fill" mode="active" pct={percent(progress, 1)} label={t('comp.navBadge.progress')} />
    </span>
  )
}

function Glyph({ entry }: { entry: Entry }) {
  const useProgress = entry.useProgress ?? noProgress
  return <BadgeGlyph icon={entry.icon} progress={useProgress()} />
}

function Badge({ entry }: { entry: Entry }) {
  const count = entry.useCount()
  const label = useAddonLabel(entry.addonId)
  if (!(count > 0)) return null
  return (
    <Link to={resolveAddonPath(entry.addonId, entry.to)} className={`${styles.badge} glass`} aria-label={label(entry.label, { count })}>
      {entry.useProgress ? (
        <AddonBoundary addonId={entry.addonId} fallback={<BadgeGlyph icon={entry.icon} progress={null} />}>
          <Glyph entry={entry} />
        </AddonBoundary>
      ) : (
        <Icon name={entry.icon} size={GLYPH} />
      )}
      <span className={styles.count}>{count > 99 ? '99+' : count}</span>
    </Link>
  )
}

export function NavBadges() {
  const entries = useAddonSlot('navBadges')
  return (
    <>
      {entries.map((e, i) => (
        <AddonBoundary key={`${e.addonId}:${i}`} addonId={e.addonId} fallback={null}>
          <Badge entry={e} />
        </AddonBoundary>
      ))}
    </>
  )
}
