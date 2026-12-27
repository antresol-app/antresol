// A glass menu anchored to a trigger button — the one menu of the app
// (Select and MultiSelect are menus too). It renders in a portal with
// position: fixed (floating.ts), so it never stretches or gets clipped by
// the card it was opened from, and it always stays inside the window: on
// the side where it fits, else on the roomier side, shortened to scroll,
// with the chosen item scrolled into view. It handles the open state,
// outside clicks, Escape (focus returns to the trigger), arrow keys between
// items and moving focus into the menu. It looks and moves like an iOS 26
// menu (Menu.module.css, the Menu tokens): it grows out of its trigger and
// shrinks back into it, on phones too. A PointMenu (a context menu) is an
// action sheet across a phone's bottom.
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent, type MouseEvent, type ReactNode, type Ref, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { FLOAT_MARGIN, pointBox, portalHost, positionFloating, revealChosen, type Placement } from './floating'
import { usePresence } from './presence'
import styles from './Menu.module.css'
import { useT } from '../i18n'
import { Slider, type SliderMark } from './Slider'
import { setQuietFocus } from './quietFocus'
import { Icon, type IconName } from '../components/Icon'

export interface TriggerProps {
  ref: Ref<HTMLButtonElement>
  'aria-haspopup': 'menu'
  'aria-expanded': boolean
  'aria-controls': string | undefined
  onClick: (e: MouseEvent) => void
}

export interface MenuProps {
  /** Accessible name of the menu. */
  label: string
  trigger: (p: TriggerProps) => ReactNode
  children: (close: (refocus?: boolean) => void) => ReactNode
  /** The side and edge it prefers; it flips when that side has no room. */
  placement?: Placement
  /** What it hangs from when that is not the trigger (the capsule a button sits in); default: the trigger. */
  anchor?: () => HTMLElement | null
  className?: string
  onOpenChange?: (open: boolean) => void
  /** A second layer of its anchor: the anchor's width and corner, its glass, not a menu's (a panel under a capsule). */
  fit?: boolean
  /** Focus the checked (else the first) item on opening; false: the content focuses itself (a field). */
  focusItem?: boolean
  /** The tallest it gets with room (px); default FLOAT_CAP. */
  maxHeight?: number
  /** A pick list (default): it opens on its checked item. false: on its first item, scrolled to the top (an app menu with a few radio groups). */
  pickList?: boolean
  /** The open menu's page, when its content is swapped in place: it is placed and focused anew for each. */
  page?: string
  /**
   * Rows may be added while it is open: it keeps its top, so no row moves
   * under the pointer (it is placed anew only when it would leave the window).
   */
  steady?: boolean
}

const ITEMS = '[role="menuitem"],[role="menuitemradio"],[role="menuitemcheckbox"]'

/** How long a closing menu stays to shrink back (--d-menu-close). */
const MENU_CLOSE_MS = 180

/** Phones: a PointMenu is a sheet across the window's bottom (Menu.module.css). */
const PHONE = '(max-width: 599px)'
const isPhone = () => typeof window.matchMedia === 'function' && window.matchMedia(PHONE).matches

// The menu element → its trigger: a Sheet opened from a menu item gives the
// focus back to the trigger, which no longer is the menu's DOM neighbour.
const triggers = new WeakMap<Element, HTMLElement>()
/** The trigger of the open menu `menu` (a [role="menu"] element). */
export const menuTrigger = (menu: Element | null): HTMLElement | null => (menu && triggers.get(menu)) ?? null

// A menu closes at once: an item that opens a Sheet is gone from the page
// by the time the Sheet looks for where focus came from. The trigger of the
// menu that just closed with focus inside it stands in for it.
let closedFrom: { trigger: HTMLElement; at: number } | null = null
/** The trigger of a menu that closed this moment with focus inside it. */
export function recentMenuTrigger(): HTMLElement | null {
  const c = closedFrom
  return c && performance.now() - c.at < 1000 && c.trigger.isConnected ? c.trigger : null
}

export function Menu({ label, trigger, children, placement = 'bottom-start', anchor, fit = false, className, onOpenChange, focusItem = true, maxHeight, pickList = true, page, steady = false }: MenuProps) {
  const [open, setOpenState] = useState(false)
  const id = useId()
  const triggerRef = useRef<HTMLButtonElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)

  const setOpen = useCallback(
    (v: boolean) => {
      setOpenState(v)
      onOpenChange?.(v)
    },
    [onOpenChange],
  )

  // Opened with a pointer: give focus back without a keyboard focus ring.
  const byPointer = useRef(false)

  const close = useCallback(
    (refocus = true) => {
      setOpen(false)
      const t = triggerRef.current
      if (t && menuRef.current?.contains(document.activeElement)) closedFrom = { trigger: t, at: performance.now() }
      if (!refocus || !t) return
      if (byPointer.current) {
        t.focus({ focusVisible: false } as FocusOptions)
        setQuietFocus(t, true) // after the focus: closed with Esc, it would count as the keyboard's
      } else t.focus()
    },
    [setOpen],
  )

  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent) => {
      const t = e.target as Node
      if (!menuRef.current?.contains(t) && !triggerRef.current?.contains(t)) close(false)
    }
    document.addEventListener('pointerdown', onDown)
    return () => document.removeEventListener('pointerdown', onDown)
  }, [open, close])

  // Placed before the first paint and kept next to the trigger while the
  // page scrolls or the window resizes.
  useLayoutEffect(() => {
    const t = triggerRef.current
    const m = menuRef.current
    if (!open || !t || !m) return
    triggers.set(m, t)
    const hung = anchor?.() ?? t
    const place = () => {
      if (fit) {
        const a = hung.getBoundingClientRect()
        m.style.width = `${a.width}px`
        m.style.borderRadius = `${a.height / 2}px`
      }
      positionFloating(hung, m, placement, maxHeight)
    }
    place()
    if (pickList) revealChosen(m, m.querySelector<HTMLElement>('[aria-checked="true"]'))
    let frame = 0
    const again = (e?: Event) => {
      // the menu's own scrolling moves nothing
      if (e?.target instanceof Node && m.contains(e.target)) return
      cancelAnimationFrame(frame)
      frame = requestAnimationFrame(place)
    }
    window.addEventListener('resize', again)
    window.addEventListener('scroll', again, true)
    // its own content changes size (a filtered list, a footer): placed again
    // at once, so a shorter menu above its trigger stays against it
    const resized = () => {
      if (steady && parseFloat(m.style.top) + m.offsetHeight <= window.innerHeight - FLOAT_MARGIN) return
      place()
    }
    const ro = typeof ResizeObserver === 'function' ? new ResizeObserver(resized) : null
    ro?.observe(m)
    if (fit) ro?.observe(hung)
    return () => {
      ro?.disconnect()
      cancelAnimationFrame(frame)
      window.removeEventListener('resize', again)
      window.removeEventListener('scroll', again, true)
    }
  }, [open, placement, anchor, fit, maxHeight, pickList, page, steady])

  useEffect(() => {
    if (!open || !focusItem) return
    const els = Array.from(menuRef.current?.querySelectorAll<HTMLElement>(ITEMS) ?? [])
    const checked = pickList ? menuRef.current?.querySelector<HTMLElement>('[aria-checked="true"]') : null
    // an item marked data-menu-aside (a button in the menu's head: «Сменить
    // профиль») is reached with the arrows but never focused first
    ;(checked ?? els.find((el) => !el.hasAttribute('data-menu-aside')) ?? els[0])?.focus({ preventScroll: true })
  }, [open, focusItem, pickList, page])

  const onKey = useMenuKeys(menuRef, close)
  // kept a moment after it closes, shrinking back into the trigger (not
  // with «Reduce motion»); meanwhile it is hidden from assistive tech and the pointer
  const { mounted, leaving } = usePresence(open, MENU_CLOSE_MS)
  // while it shrinks away its content is the last one drawn, the same
  // elements, so nothing in it renders again (a panel that focuses itself
  // on render must not take the focus back from the trigger)
  const shown = useRef<ReactNode>(null)
  if (open) shown.current = children(close)

  return (
    <div className={styles.root}>
      {trigger({
        ref: triggerRef,
        'aria-haspopup': 'menu',
        'aria-expanded': open,
        'aria-controls': open ? id : undefined,
        onClick: (e) => {
          byPointer.current = e.detail > 0
          setOpen(!open)
        },
      })}
      {createPortal(
        mounted && (
            <div
              ref={open ? menuRef : undefined}
              id={open ? id : undefined}
              role="menu"
              // opened with a pointer: the focused item is highlighted, without the keyboard ring
              data-pointer={byPointer.current || undefined}
              data-leaving={leaving || undefined}
              aria-hidden={leaving || undefined}
              inert={leaving || undefined}
              aria-label={label}
              className={[styles.menu, fit ? `${styles.fit} glass` : 'glass-strong', className].filter(Boolean).join(' ')}
              onKeyDown={onKey}
            >
              {shown.current}
            </div>
          ),
        portalHost(triggerRef.current),
      )}
    </div>
  )
}

/** Arrow keys, Home/End between the items; Escape and Tab close it, focus back where it was opened from. */
function useMenuKeys(menuRef: RefObject<HTMLDivElement | null>, close: (refocus?: boolean) => void) {
  return (e: KeyboardEvent<HTMLDivElement>) => {
    const els = Array.from(menuRef.current?.querySelectorAll<HTMLElement>(ITEMS) ?? []).filter(
      (el) => el.getAttribute('aria-disabled') !== 'true',
    )
    const i = els.indexOf(document.activeElement as HTMLElement)
    // a field in the menu (a studio's name) keeps its own editing keys
    const inField = e.target instanceof HTMLInputElement || e.target instanceof HTMLTextAreaElement
    // a slider in the menu keeps all its own arrows (up and down move it, as the right and left do)
    if (e.target instanceof HTMLInputElement && e.target.type === 'range' && e.key !== 'Escape' && e.key !== 'Tab') {
      e.stopPropagation()
      return
    }
    const go = (n: number) => {
      e.preventDefault()
      e.stopPropagation()
      els[(n + els.length) % els.length]?.focus()
    }
    if (e.key === 'Escape') {
      e.preventDefault()
      e.stopPropagation()
      close()
    } else if (e.key === 'ArrowDown') go(i + 1)
    else if (e.key === 'ArrowUp') go(i - 1)
    else if (e.key === 'Home' && !inField) go(0)
    else if (e.key === 'End' && !inField) go(els.length - 1)
    else if (e.key === 'Tab') {
      // back on the trigger, as a macOS menu: the menu sits in a portal at the
      // end of the page, so the browser's next stop would be past the page
      e.preventDefault()
      e.stopPropagation()
      close()
    } else if (e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === ' ') e.stopPropagation()
  }
}

export interface PointMenuProps {
  /** Where it was asked for (a right click, a long press): its corner goes there. */
  x: number
  y: number
  /** Accessible name; on a phone also its heading. */
  label: string
  /** refocus: Escape or Tab (focus goes back to what was right-clicked), not a click elsewhere. */
  onClose: (refocus?: boolean) => void
  children: ReactNode
  className?: string
}

/**
 * A context menu: the same menu, opened at a point instead of under a
 * trigger (Files' right click). It flips and clamps by the same rules
 * (floating.ts); on a phone it is the same sheet across the bottom, with
 * its subject as the heading. Mounted while open; a click elsewhere, the
 * window losing focus or resizing closes it.
 */
export function PointMenu({ x, y, label, onClose, children, className }: PointMenuProps) {
  const ref = useRef<HTMLDivElement>(null)
  const latest = useRef(onClose)
  latest.current = onClose
  const close = useCallback((refocus = true) => latest.current(refocus), [])
  const onKey = useMenuKeys(ref, close)
  const t = useT()
  const phone = isPhone()

  useLayoutEffect(() => {
    const m = ref.current
    if (!m || isPhone()) return
    positionFloating(pointBox(x, y), m, 'bottom-start', undefined, 0)
  }, [x, y])

  useEffect(() => {
    ref.current?.querySelector<HTMLElement>(`:is(${ITEMS}):not([aria-disabled="true"])`)?.focus({ preventScroll: true })
    const down = (e: PointerEvent) => {
      if (!ref.current?.contains(e.target as Node)) close(false)
    }
    const away = () => close(false)
    document.addEventListener('pointerdown', down, true)
    window.addEventListener('blur', away)
    window.addEventListener('resize', away)
    return () => {
      document.removeEventListener('pointerdown', down, true)
      window.removeEventListener('blur', away)
      window.removeEventListener('resize', away)
    }
  }, [close])

  return createPortal(
    <div
      ref={ref}
      role="menu"
      aria-label={label}
      data-pointer
      className={[styles.menu, phone && styles.sheet, 'glass-strong', className].filter(Boolean).join(' ')}
      onKeyDown={onKey}
      onContextMenu={(e) => e.preventDefault()}
      // an item's own onSelect runs first (the click's target), then the click
      // bubbles here and closes the menu; a disabled item closes nothing
      onClick={(e) => {
        const item = (e.target as Element).closest(ITEMS)
        if (item && item.getAttribute('aria-disabled') !== 'true') close(false)
      }}
    >
      {phone && <MenuHeading>{label}</MenuHeading>}
      {children}
      {/* an iOS action sheet ends with «Отменить» */}
      {phone && (
        <>
          <MenuSeparator />
          <button type="button" className={`${styles.item} ${styles.cancel}`} onClick={() => close(true)}>
            {t('common.cancelAction')}
          </button>
        </>
      )}
    </div>,
    document.body,
  )
}

export interface MenuItemProps {
  label: string
  /** A first column before the label (an offer's picture: «4K HDR»), aligned across the rows that have one ('': an empty cell). */
  column?: string
  /** Quiet text at the row's end (an offer's source); unlike `shortcut` it is part of the row and shows on phones. */
  trail?: string
  /** A second line under the label (a profile's role); several: one line each. */
  detail?: string | string[]
  checked?: boolean
  disabled?: boolean
  icon?: ReactNode
  /** Renders as a link (downloads). */
  href?: string
  download?: boolean
  /** Red: the action deletes something. */
  destructive?: boolean
  /** The accessible name when the label alone is too short («Раньше» → «Субтитры раньше на 0,25 с»). */
  ariaLabel?: string
  /** A capsule after the label («Очищено»); `title` is its tooltip. Hidden from assistive tech: say it in `ariaLabel`. */
  badge?: { text: string; title?: string }
  /** With `checked`: one of several that can be on together (a checkbox item, not a radio). */
  multi?: boolean
  /** The label's language when it is not the page's (a language's own name). */
  lang?: string
  /** A key that does the same, at the trailing edge (macOS): «⌘I». */
  shortcut?: string
  /** Reached with the arrows but never focused first (a menu's head: the profile). */
  aside?: boolean
  onSelect?: () => void
}

/** One row of a Menu. With `checked` defined it is a radio item (`multi`: a checkbox item) with a check mark. */
export function MenuItem({ label, column, trail, detail, checked, disabled, icon, href, download, destructive, ariaLabel, badge, multi, lang, shortcut, aside, onSelect }: MenuItemProps) {
  const role = checked === undefined ? 'menuitem' : multi ? 'menuitemcheckbox' : 'menuitemradio'
  const content = (
    <>
      {checked !== undefined && (
        <span className={styles.check} aria-hidden>
          {checked ? (
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.6" strokeLinecap="round" strokeLinejoin="round">
              <path d="m5 12.5 4.5 4.5L19 7.5" />
            </svg>
          ) : null}
        </span>
      )}
      {icon && <span className={styles.icon}>{icon}</span>}
      {column !== undefined && <span className={styles.column}>{column}</span>}
      <span className={styles.text}>
        {badge ? (
          <span className={styles.labelRow}>
            <span className={styles.label} lang={lang}>
                {label}
              </span>
            <span className={styles.badge} title={badge.title} aria-hidden="true">
              {badge.text}
            </span>
          </span>
        ) : (
          <span className={styles.label} lang={lang}>
          {label}
        </span>
        )}
        {(Array.isArray(detail) ? detail : detail ? [detail] : []).map((d) => (
          <span key={d} className={styles.detail}>
            {d}
          </span>
        ))}
      </span>
      {trail !== undefined && <span className={styles.trail}>{trail}</span>}
      {shortcut && (
        <span className={styles.shortcut} aria-hidden>
          {shortcut}
        </span>
      )}
    </>
  )
  if (href && !disabled) {
    return (
      <a role={role} tabIndex={-1} className={styles.item} href={href} download={download || undefined} onClick={onSelect}>
        {content}
      </a>
    )
  }
  return (
    <button
      type="button"
      role={role}
      tabIndex={-1}
      className={[styles.item, destructive && styles.destructive, column !== undefined && styles.columns].filter(Boolean).join(' ')}
      aria-checked={checked}
      aria-label={ariaLabel}
      aria-disabled={disabled || undefined}
      data-menu-aside={aside || undefined}
      onClick={() => !disabled && onSelect?.()}
    >
      {content}
    </button>
  )
}

export function MenuHeading({ children }: { children: ReactNode }) {
  return <div className={styles.heading}>{children}</div>
}

export function MenuSeparator() {
  return <div className={styles.sep} role="separator" />
}

export interface MenuSegmentsProps<T extends string> {
  /** The row's name (its group's accessible name). */
  label: string
  value: T
  options: { value: T; label: string }[]
  onChange: (v: T) => void
}

/** A row of choices inside a menu (the reader's margins and columns): each is a menu item, so the arrows move between them. */
export function MenuSegments<T extends string>({ label, value, options, onChange }: MenuSegmentsProps<T>) {
  return (
    <div className={styles.segments} role="group" aria-label={label}>
      {options.map((o) => (
        <button key={o.value} type="button" role="menuitemradio" tabIndex={-1} aria-checked={o.value === value} className={styles.segment} onClick={() => onChange(o.value)}>
          {o.label}
        </button>
      ))}
    </div>
  )
}

interface StepProps {
  /** The button's accessible name. */
  label: string
  /** What it shows («A−»). */
  children: ReactNode
  /** At its end: dimmed and does nothing, but stays in the menu's arrow order. */
  disabled?: boolean
  onPress: () => void
}

export interface MenuStepperProps {
  /** The row's name (its group's accessible name). */
  label: string
  /** The value between the two buttons («100 %»), announced when it changes. */
  value: ReactNode
  less: StepProps
  more: StepProps
}

/** Less, the value, more: the reader's text size. Both buttons are menu items. */
export function MenuStepper({ label, value, less, more }: MenuStepperProps) {
  const step = (p: StepProps) => (
    <button type="button" role="menuitem" tabIndex={-1} className={styles.step} aria-label={p.label} aria-disabled={p.disabled || undefined} onClick={() => !p.disabled && p.onPress()}>
      {p.children}
    </button>
  )
  return (
    <div className={styles.stepper} role="group" aria-label={label}>
      {step(less)}
      <span className={styles.stepValue} aria-live="polite">
        {value}
      </span>
      {step(more)}
    </div>
  )
}

export interface MenuSliderProps {
  /** The slider's accessible name. */
  label: string
  /** What the head shows («Баланс»); the slider's name when absent. */
  title?: string
  /** The value, written out at the head's end («50 %»). */
  valueLabel?: string
  value: number
  onChange: (v: number) => void
  min?: number
  max?: number
  step?: number
  /** Glyphs at the slider's two ends (decorative: the slider's name says what it is). */
  ends?: [IconName, IconName]
  /** Strokes across the track. */
  marks?: SliderMark[]
  /** What the value reads as for assistive tech. */
  valueText?: string
}

/** One value out of a range inside a menu panel (the together capsule's balance): a head with the title and the value, the slider between two glyphs, strokes across its track. The slider is the one control; Escape closes the menu. */
export function MenuSlider({ label, title, valueLabel, value, onChange, min, max, step, ends, marks, valueText }: MenuSliderProps) {
  const glyph = (name: IconName) => (
    <span className={styles.sliderEnd} aria-hidden>
      <Icon name={name} size={20} strokeWidth={1.6} />
    </span>
  )
  return (
    <div className={styles.sliderRow}>
      <div className={styles.sliderHead}>
        <span className={styles.sliderTitle}>{title ?? label}</span>
        {valueLabel && <span className={styles.sliderValue}>{valueLabel}</span>}
      </div>
      <div className={styles.sliderBody}>
        {ends && glyph(ends[0])}
        <Slider label={label} value={value} onChange={onChange} min={min} max={max} step={step} valueText={valueText} thumb="always" size="large" marks={marks} autoFocus />
        {ends && glyph(ends[1])}
      </div>
    </div>
  )
}
