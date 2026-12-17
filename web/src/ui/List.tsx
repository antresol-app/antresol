// The System Settings list. GroupedSection: a section's name over a rounded
// glass group of rows, an optional footnote under it (`action`: one action on
// the whole group at the end of its name; `dimmed`: the labels and hints step
// back while the switch the group depends on is off). ListRow: one setting
// or one item — optional leading media, the label and its hint on the left,
// the control or the trailing actions on the right. ListLinkRow: a row that
// opens something (a sheet, a page, with `to` a link to an address of the
// app), as a System Settings row with a chevron. ListSelectRow: a row that
// chooses, with the choice's check at the trailing edge. ListRow and
// ListLinkRow may carry a progress bar under their text (`progress`: work
// under way, as iOS lists a download) and keep a title of any length to one
// line and its hint to two (`clamp`).
// iOS 26 Settings' rule for a row's control: a COMPACT one (a switch, a pop-up,
// an icon button, a figure — the parts mark themselves with data-row-compact)
// stands on the label's line, at the trailing edge, and the text gives way to
// it: the label wraps (at its longest word at the least), a choice is cut by
// its ellipsis, the control never drops under the text, and never makes the row
// taller than its text. Anything else (a button, a group of buttons, a field)
// takes its place in the layout and the text (the label and, under it, its hint,
// bar and live line) keeps a column it can be read in (--row-text-min): when the
// two do not fit the control goes under the whole text — label, hint, then
// buttons, as iOS lays them — and wraps in its own width. Beside a compact
// control the hint, the bar and the live line stand under label and control, as
// wide as the row. A segmented control, which needs the width, takes a line of
// its own on a phone, under the text. An action is
// a row of its own (`ListSelectRow tone`), a way to another screen a
// `ListLinkRow`. Two flags put the control under the text whatever the room:
// `wide` (a form, an ordered list) and `stack` (a list item's figures or
// several controls, on a phone: a file's sizes, a device's pop-up and menu),
// and a row with a figure and a chevron of its own (`value`, `disclosure`)
// keeps its control under the text on a phone too — unless the control is a
// compact one alone (a round icon button), which stays on the first line,
// before the figure and the chevron. `accessory`: one compact
// control at the trailing edge, centred on the whole row however many lines
// the text has, as iOS draws a transfer's ✕ in Files; the bar and the live
// line (with `statusEnd`, a figure at its trailing end) keep the text's width.
import type { ReactNode } from 'react'
import { Link } from 'react-router'
import { Icon } from '../components/Icon'
import { IconButton } from './IconButton'
import { ProgressBar, type ProgressTone } from './ProgressBar'
import { RowLine } from './rowLine'
import { SettingsIcon, type SettingsGlyph, type SettingsTint } from './SettingsIcon'
import styles from './List.module.css'

export function GroupedSection({
  title,
  action,
  footer,
  children,
  id,
  className,
  dimmed,
}: {
  title?: ReactNode
  /** One action on the whole group, at the trailing end of its name («Отпустить все»): a `Button variant="link"`. */
  action?: ReactNode
  footer?: ReactNode
  children: ReactNode
  id?: string
  className?: string
  /** The rows' text is dimmed: what they set does nothing now (their controls are disabled by the caller). */
  dimmed?: boolean
}) {
  const heading = title && (
    <h3 className={styles.title} id={id}>
      {title}
    </h3>
  )
  return (
    <section className={[styles.section, dimmed ? styles.dimmed : '', className].filter(Boolean).join(' ')} aria-labelledby={title && id ? id : undefined}>
      {action ? (
        <div className={styles.head}>
          {heading}
          <span className={styles.action}>{action}</span>
        </div>
      ) : (
        heading
      )}
      <ul className={styles.group}>{children}</ul>
      {footer && <p className={styles.foot}>{footer}</p>}
    </section>
  )
}

/** A row's progress bar: how far its work is (0…1), named for assistive tech. */
export interface RowProgress {
  value: number
  label: string
  tone?: ProgressTone
}

/** The text classes of a clamped row: the label on one line, the hint on two. */
const clampLabel = (clamp?: boolean) => [styles.label, clamp ? styles.clampOne : ''].filter(Boolean).join(' ')
const clampHint = (clamp?: boolean) => [styles.hint, clamp ? styles.clampTwo : ''].filter(Boolean).join(' ')

export interface ListRowProps {
  label: ReactNode
  hint?: ReactNode
  /** A live line under the hint («Сохранено», a scan's result). */
  status?: ReactNode
  /** The live line is a warning (the warning tint): the setting is on but cannot work yet. */
  statusTone?: 'warning'
  /** A figure at the trailing end of the live line, the status on its leading end (a transfer's sizes beside its stage). */
  statusEnd?: ReactNode
  /** A poster, an avatar or an icon before the text. */
  leading?: ReactNode
  /** The control, or the trailing actions. */
  children?: ReactNode
  /** The label's id (a control's aria-labelledby). */
  id?: string
  /** The hint's id (a control's aria-describedby). */
  hintId?: string
  /** A list item, not a setting: its figures or several controls (a file's sizes, a device's pop-up and menu) go under the text on a phone, in its column. */
  stack?: boolean
  /** The control is a form or an ordered list: always under the text, over the row's width. */
  wide?: boolean
  /** A figure at the trailing edge, after the control, as a link row's value («3 %»). */
  value?: ReactNode
  /** The row also opens a screen: a chevron button after the control, where a link row has its chevron.
   * null: this row opens none, but its neighbours do — the chevron's place stays empty. */
  disclosure?: { label: string; onOpen: () => void } | null
  /** A bar under the text: how far the row's work is. */
  progress?: RowProgress
  /** The label keeps to one line, the hint to two (cut with an ellipsis). */
  clamp?: boolean
  /** One compact control (an IconButton) at the trailing edge, centred on the whole row: a transfer's ✕. */
  accessory?: ReactNode
  className?: string
}

export function ListRow({ label, hint, status, statusTone, statusEnd, leading, children, id, hintId, stack, wide, value, disclosure, progress, clamp, accessory, className }: ListRowProps) {
  const hasValue = value != null && value !== ''
  const trail = hasValue || disclosure !== undefined
  const control = children != null && children !== false
  // a plain row: the text (label, hint, bar, live line) and the control share the line
  const lined = control && !trail && !stack && !wide
  const under = (
    <>
      {hint && (
        <p className={clampHint(clamp)} id={hintId}>
          {hint}
        </p>
      )}
      {progress && <ProgressBar className={styles.progress} value={progress.value} label={progress.label} tone={progress.tone} />}
      {status && !statusEnd && (
        <p className={[styles.hint, statusTone === 'warning' ? styles.warn : ''].filter(Boolean).join(' ')} role="status">
          {status}
        </p>
      )}
      {statusEnd && (
        <div className={[styles.hint, styles.statusLine, statusTone === 'warning' ? styles.warn : ''].filter(Boolean).join(' ')}>
          <span role="status">{status}</span>
          <span className={styles.statusEnd}>{statusEnd}</span>
        </div>
      )}
    </>
  )
  const trailing = accessory != null && accessory !== false && (
    <div className={styles.accessory} data-row-accessory>
      {accessory}
    </div>
  )
  const name = (
    <div className={clampLabel(clamp)} id={id}>
      {label}
    </div>
  )
  return (
    <li className={[styles.row, stack ? styles.stack : '', wide ? styles.wide : '', trail ? styles.trailed : '', className].filter(Boolean).join(' ')}>
      {leading && <div className={styles.leading}>{leading}</div>}
      {lined ? (
        <div className={styles.body}>
          <div className={styles.line}>
            <div className={styles.text}>
              {name}
              {under}
            </div>
            <div className={styles.control}>
              <RowLine>{children}</RowLine>
            </div>
          </div>
        </div>
      ) : (
        <>
          <div className={styles.text}>
            {name}
            {under}
          </div>
          {control && <div className={styles.control}>{children}</div>}
          {trail && (
            <div className={styles.trail}>
              {hasValue && <span className={styles.value}>{value}</span>}
              {disclosure && <IconButton className={styles.disclosure} icon="chevronRight" size="xs" variant="plain" label={disclosure.label} onClick={disclosure.onOpen} />}
              {disclosure === null && <span className={styles.noDisclosure} aria-hidden />}
            </div>
          )}
        </>
      )}
      {trailing}
    </li>
  )
}

export interface ListLinkRowProps {
  label: ReactNode
  /** One short line under the label. */
  hint?: ReactNode
  /** The current choice, dimmed before the chevron («Включены», «2»). */
  value?: ReactNode
  /** The value is a status: a dot in the tone before it, and the tone for a problem's words
   * (success: a dot and the dimmed word; neutral: a grey dot; warning, destructive: the dot and the word). */
  valueTone?: 'success' | 'neutral' | 'warning' | 'destructive'
  /** A white glyph on a coloured tile before the text, as System Settings has (ui/SettingsIcon). */
  icon?: SettingsGlyph
  /** The tile's colour, a palette name. */
  tint?: SettingsTint
  /** Something else before the text in place of the tile (a channel's logo). */
  leading?: ReactNode
  onOpen?: () => void
  /** The row does nothing now and steps back (a button only: a link row is never disabled). */
  disabled?: boolean
  /** The row is a link to this address of the app (no onOpen needed). */
  to?: string
  /** A bar under the text: how far the row's work is. */
  progress?: RowProgress
  /** The label keeps to one line, the hint to two (cut with an ellipsis). */
  clamp?: boolean
  className?: string
}

export function ListLinkRow({ label, hint, value, valueTone, icon, tint, leading, onOpen, disabled, to, progress, clamp, className }: ListLinkRowProps) {
  const inner = (
    <>
      {icon ? <SettingsIcon glyph={icon} tint={tint ?? 'gray'} /> : leading}
      <span className={styles.text}>
        <span className={clampLabel(clamp)}>{label}</span>
        {hint && <span className={clampHint(clamp)}>{hint}</span>}
        {progress && <ProgressBar className={styles.progress} value={progress.value} label={progress.label} tone={progress.tone} />}
      </span>
      {value != null && value !== '' && (
        <span className={styles.value} data-tone={valueTone}>
          {value}
        </span>
      )}
      <Icon name="chevronRight" size={16} className={styles.chevron} />
    </>
  )
  return (
    <li className={[styles.row, styles.link, className].filter(Boolean).join(' ')}>
      {to !== undefined ? (
        <Link to={to} className={styles.linkButton} onClick={onOpen}>
          {inner}
        </Link>
      ) : (
        <button type="button" className={styles.linkButton} disabled={disabled} onClick={onOpen}>
          {inner}
        </button>
      )}
    </li>
  )
}

export interface ListSelectRowProps {
  label: ReactNode
  /** One short line under the label. */
  hint?: ReactNode
  /** A picture, an icon or a badge before the text. */
  leading?: ReactNode
  /** The chosen one of the rows beside it: the check shows and the row reads as pressed.
   * Leave it out for a row that only acts («Другой источник…»), which has no check. */
  selected?: boolean
  disabled?: boolean
  /** An action row's word, as Settings has them: «Добавить модель…», «Проверить» (accent), «Удалить» (destructive). */
  tone?: 'accent' | 'destructive'
  onSelect: () => void
  /** The row's own id (an anchor to scroll to). */
  id?: string
  className?: string
}

export function ListSelectRow({ label, hint, leading, selected, disabled, tone, onSelect, id, className }: ListSelectRowProps) {
  return (
    <li id={id} className={[styles.row, styles.link, tone ? styles[tone] : '', className].filter(Boolean).join(' ')}>
      <button type="button" className={styles.linkButton} aria-pressed={selected} disabled={disabled} onClick={onSelect}>
        {leading}
        <span className={styles.text}>
          <span className={styles.label}>{label}</span>
          {hint && <span className={styles.hint}>{hint}</span>}
        </span>
        {selected !== undefined && (
          <span className={styles.check} aria-hidden>
            {selected && <Icon name="check" size={16} strokeWidth={2.4} />}
          </span>
        )}
      </button>
    </li>
  )
}
