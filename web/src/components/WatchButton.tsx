// «Смотреть» as one white capsule: the main part runs the current way of
// watching, the ▾ segment opens a menu of the other ways (radios) and extra
// actions. With a single way and no extras it is just the plain button. With
// `offers` the menu lists them instead (the ways are then one step further),
// and `detail` under the label says what the main part starts.
import { useCallback, useRef, useState } from 'react'
import { useT } from '../i18n'
import { Button } from '../ui/Button'
import { MenuItem, MenuSeparator, Menu } from '../ui/Menu'
import styles from './WatchButton.module.css'

export interface WatchWay {
  id: string
  label: string
  run: () => void
}

/** An offer as a row of the menu. */
export interface OfferRow {
  /** The same row in a later list of offers. */
  key: string
  quality: string
  sound: string
  source: string
  /** The one the main part starts. */
  checked: boolean
  onSelect: () => void
}

export const MAX_OFFER_ROWS = 6

export interface WatchOffers {
  /** Best first. While the menu is open new ones are added below and none moves. */
  rows: OfferRow[]
  /** The item under the rows; without `onSelect` it shows the ways in the menu's place. */
  other: { label: string; onSelect?: () => void }
}

export interface WatchButtonProps {
  /** A second, small line under the label. */
  detail?: string
  /** What the main part does instead of running the current way. */
  onPress?: () => void
  offers?: WatchOffers
  /** «Смотреть», or the resume / episode label from ActionBar. */
  label: string
  /** Menu order. Must not be empty: the main part always runs one of them. */
  ways: WatchWay[]
  /** Id of the way the main part runs. */
  current: string
  /** Called after a menu choice ran, so the caller can remember it. */
  onChoose?: (id: string) => void
  /**
   * Draw the ▾ even with one way and no extras: a way may still come (an
   * addon's that is still asking), and the capsule does not change its
   * shape when it does.
   */
  menu?: boolean
  /** Offers may come and bring the ▾: the main button keeps its place in the page (and its focus) when they do. */
  offerable?: boolean
  /** Plain menu items under a separator. */
  extra?: { label: string; run: () => void }[]
  size?: 'large' | 'small'
  /** Which edge of the capsule the menu lines up with: start on item pages (the row starts at the left), end on cards at the right. */
  placement?: 'bottom-start' | 'bottom-end'
  loading?: boolean
  disabled?: boolean
}

export function WatchButton({ label, detail, onPress, offers, ways, current, onChoose, menu = false, offerable = false, extra = [], size = 'large', placement = 'bottom-start', loading, disabled }: WatchButtonProps) {
  const t = useT()
  const way = ways.find((w) => w.id === current) ?? ways[0]!
  const hasOffers = Boolean(offers && offers.rows.length > 0)
  const hasMenu = ways.length > 1 || extra.length > 0 || menu || hasOffers
  // the ways as radios: more than one, or the one of a kept ▾
  const radios = ways.length > 1 || menu

  // what an open menu shows was settled when it opened: offers that come later do not swap it
  const [open, setOpen] = useState<'offers' | 'ways' | null>(null)
  const offersNow = useRef(hasOffers)
  offersNow.current = hasOffers
  const onOpenChange = useCallback((o: boolean) => setOpen(o ? (offersNow.current ? 'offers' : 'ways') : null), [])
  // the rows of the open list stay where they are; newer ones go below
  const held = useRef<OfferRow[] | null>(null)
  let rows = offers?.rows.slice(0, MAX_OFFER_ROWS) ?? []
  if (open !== 'offers') held.current = null
  else {
    const prev = held.current
    if (prev) {
      const now = new Map((offers?.rows ?? []).map((r) => [r.key, r]))
      rows = [
        ...prev.map((r) => now.get(r.key) ?? { ...r, checked: false }),
        ...(offers?.rows ?? []).filter((r) => !prev.some((p) => p.key === r.key)),
      ].slice(0, MAX_OFFER_ROWS)
    }
    held.current = rows
  }
  const group = useRef<HTMLDivElement>(null)
  const capsule = useCallback(() => group.current, [])

  const content = detail ? (
    <span className={styles.two}>
      <span>{label}</span>
      <span className={styles.detail}>{detail}</span>
    </span>
  ) : (
    label
  )
  const main = onPress ?? way.run

  if (!hasMenu && !offerable) {
    return (
      <Button size={size} icon="play" loading={loading} disabled={disabled} onClick={main}>
        {content}
      </Button>
    )
  }

  const pick = (close: () => void, w: WatchWay) => {
    close()
    w.run()
    onChoose?.(w.id)
  }

  return (
    <div className={styles.group} ref={group}>
      <Button className={hasMenu ? styles.main : undefined} size={size} icon="play" loading={loading} disabled={disabled} onClick={main}>
        {content}
      </Button>
      {hasMenu && (
        <Menu
          label={t('comp.action.otherWays')}
          placement={placement}
          // the offers line up with the whole capsule
          anchor={open === 'offers' ? capsule : undefined}
          page={open ?? undefined}
          steady={open === 'offers'}
          onOpenChange={onOpenChange}
          trigger={(p) => (
            <Button
              {...p}
              className={styles.more}
              size={size}
              icon="chevronDown"
              aria-label={t('comp.action.otherWays')}
              disabled={disabled || loading}
            />
          )}
        >
          {(close) =>
            open === 'offers' ? (
              <>
                {rows.map((r) => (
                  <MenuItem
                    key={r.key}
                    column={r.quality}
                    label={r.sound}
                    trail={r.source}
                    ariaLabel={[r.quality, r.sound, r.source].filter(Boolean).join(', ')}
                    checked={r.checked}
                    onSelect={() => {
                      close()
                      r.onSelect()
                    }}
                  />
                ))}
                <MenuSeparator />
                <MenuItem
                  label={offers!.other.label}
                  onSelect={() => {
                    const act = offers!.other.onSelect
                    if (!act) return setOpen('ways')
                    close()
                    act()
                  }}
                />
              </>
            ) : (
              <>
                {radios && ways.map((w) => <MenuItem key={w.id} label={w.label} checked={w.id === way.id} onSelect={() => pick(close, w)} />)}
                {radios && extra.length > 0 && <MenuSeparator />}
                {extra.map((x) => (
                  <MenuItem
                    key={x.label}
                    label={x.label}
                    onSelect={() => {
                      close()
                      x.run()
                    }}
                  />
                ))}
              </>
            )
          }
        </Menu>
      )}
    </div>
  )
}
