// The System Settings list. GroupedSection: a section's name over a rounded
// glass group of rows, an optional footnote under it (`action`: one action on
// the whole group at the end of its name; `dimmed`: the labels and hints step
// back while the switch the group depends on is off). ListRow: one setting
// or one item — optional leading media, the label and its hint on the left,
// the control or the trailing actions on the right. ListLinkRow: a row that
// opens something (a sheet, a page, with `to` a link to an address of the
// app), as a System Settings row with a chevron. ListSelectRow: a row that
// chooses, with the choice's check at the trailing edge.
// A plain row keeps its text at least --row-text-min wide on a phone: a
// control that would squeeze it goes under it. `stack` and `wide` put the
// control under the text always; `shrink` lets a pop-up cut its choice with an
// ellipsis (at most 40% of a wide row) before the label breaks inside a word.
import type { ReactNode } from 'react'
import { Link } from 'react-router'
import { Icon } from '../components/Icon'
import { IconButton } from './IconButton'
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

export interface ListRowProps {
  label: ReactNode
  hint?: ReactNode
  /** A live line under the hint («Сохранено», a scan's result). */
  status?: ReactNode
  /** The live line is a warning (the warning tint): the setting is on but cannot work yet. */
  statusTone?: 'warning'
  /** A poster, an avatar or an icon before the text. */
  leading?: ReactNode
  /** The control, or the trailing actions. */
  children?: ReactNode
  /** The label's id (a control's aria-labelledby). */
  id?: string
  /** The hint's id (a control's aria-describedby). */
  hintId?: string
  stack?: boolean
  wide?: boolean
  /** The control gives way to the text (a pop-up with a long choice). */
  shrink?: boolean
  /** A figure at the trailing edge, after the control, as a link row's value («3 %»). */
  value?: ReactNode
  /** The row also opens a screen: a chevron button after the control, where a link row has its chevron.
   * null: this row opens none, but its neighbours do — the chevron's place stays empty. */
  disclosure?: { label: string; onOpen: () => void } | null
  className?: string
}

export function ListRow({ label, hint, status, statusTone, leading, children, id, hintId, stack, wide, shrink, value, disclosure, className }: ListRowProps) {
  const hasValue = value != null && value !== ''
  const trail = hasValue || disclosure !== undefined
  return (
    <li className={[styles.row, stack ? styles.stack : '', wide ? styles.wide : '', shrink ? styles.shrink : '', trail ? styles.trailed : '', className].filter(Boolean).join(' ')}>
      {leading && <div className={styles.leading}>{leading}</div>}
      <div className={styles.text}>
        <div className={styles.label} id={id}>
          {label}
        </div>
        {hint && (
          <p className={styles.hint} id={hintId}>
            {hint}
          </p>
        )}
        {status && (
          <p className={[styles.hint, statusTone === 'warning' ? styles.warn : ''].filter(Boolean).join(' ')} role="status">
            {status}
          </p>
        )}
      </div>
      {children != null && children !== false && <div className={styles.control}>{children}</div>}
      {trail && (
        <div className={styles.trail}>
          {hasValue && <span className={styles.value}>{value}</span>}
          {disclosure && <IconButton className={styles.disclosure} icon="chevronRight" size="xs" variant="plain" label={disclosure.label} onClick={disclosure.onOpen} />}
          {disclosure === null && <span className={styles.noDisclosure} aria-hidden />}
        </div>
      )}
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
  className?: string
}

export function ListLinkRow({ label, hint, value, valueTone, icon, tint, leading, onOpen, disabled, to, className }: ListLinkRowProps) {
  const inner = (
    <>
      {icon ? <SettingsIcon glyph={icon} tint={tint ?? 'gray'} /> : leading}
      <span className={styles.text}>
        <span className={styles.label}>{label}</span>
        {hint && <span className={styles.hint}>{hint}</span>}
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
  className?: string
}

export function ListSelectRow({ label, hint, leading, selected, disabled, tone, onSelect, className }: ListSelectRowProps) {
  return (
    <li className={[styles.row, styles.link, tone ? styles[tone] : '', className].filter(Boolean).join(' ')}>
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
