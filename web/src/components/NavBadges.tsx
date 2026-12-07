// The counts addons put beside the navigation (their `navBadges`): each in
// its own boundary, so a count that throws takes only its badge away.
// Hidden at 0, `99+` above 99; the label is the addon's string taking {count}.
// With the addon's `useProgress` (0..1) the glyph sits inside a progress ring
// (ui/StatusRing's ProgressRing: the arc runs clockwise from 12 o'clock); null or none: the
// plain glyph. A `useProgress` that throws costs the ring only.
import { Link } from 'react-router'
import { AddonBoundary, resolveAddonPath, useAddonLabel, useAddonSlot } from '../addons/slots'
import type { Contribution } from '../addons/registry'
import { useT } from '../i18n'
import { percent, ProgressRing } from '../ui/StatusRing'
import { Icon, type IconName } from './Icon'
import styles from './NavBadges.module.css'

type Entry = Contribution<'navBadges'>

/** The ring's outer diameter and stroke, px, and the glyph inside it (beside the ring the plain glyph is 20). */
const RING = 24
const RING_STROKE = 2.4
const RING_GLYPH = 14
const RING_GLYPH_STROKE = 2.4

/** A glyph that is an arrow in a circle is drawn as the bare arrow inside the ring: the ring is its circle. */
const BARE: Partial<Record<IconName, IconName>> = { download: 'arrowDown' }

const noProgress = (): null => null

function Glyph({ entry }: { entry: Entry }) {
  const t = useT()
  const useProgress = entry.useProgress ?? noProgress
  const progress = useProgress()
  if (typeof progress !== 'number' || !Number.isFinite(progress)) return <Icon name={entry.icon} size={20} />
  return (
    <span className={styles.ring} style={{ width: RING, height: RING }}>
      <Icon name={BARE[entry.icon] ?? entry.icon} size={RING_GLYPH} strokeWidth={RING_GLYPH_STROKE} />
      <ProgressRing diameter={RING} stroke={RING_STROKE} track="fill" mode="active" pct={percent(progress, 1)} label={t('comp.navBadge.progress')} />
    </span>
  )
}

function Badge({ entry }: { entry: Entry }) {
  const count = entry.useCount()
  const label = useAddonLabel(entry.addonId)
  if (!(count > 0)) return null
  return (
    <Link to={resolveAddonPath(entry.addonId, entry.to)} className={`${styles.badge} glass`} aria-label={label(entry.label, { count })}>
      <AddonBoundary addonId={entry.addonId} fallback={<Icon name={entry.icon} size={20} />}>
        <Glyph entry={entry} />
      </AddonBoundary>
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
