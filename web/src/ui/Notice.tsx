// A notice: a tinted ground (plain: none, the ground is its container's, a glass card) with a glyph, a message and, optionally, the
// actions that answer it («Подтвердить», «Оставить старый список»). For a
// state that waits for the viewer or a problem worth reading — not for a
// passing confirmation (that is a Toast). `as="li"` puts it inside a
// GroupedSection as a row of the group (its first, or its last under the choices).
import type { ReactNode } from 'react'
import { Icon, type IconName } from '../components/Icon'
import styles from './Notice.module.css'

export type NoticeTone = 'warning' | 'accent' | 'plain' | 'destructive'

export function Notice({
  tone = 'warning',
  icon = tone === 'accent' || tone === 'plain' ? 'info' : 'warning',
  title,
  children,
  actions,
  as: Tag = 'div',
  className,
}: {
  tone?: NoticeTone
  icon?: IconName
  title?: ReactNode
  children?: ReactNode
  actions?: ReactNode
  as?: 'div' | 'li'
  className?: string
}) {
  return (
    <Tag className={[styles.notice, styles[tone], className].filter(Boolean).join(' ')} role={tone === 'accent' || tone === 'plain' ? 'status' : 'alert'}>
      <span className={styles.glyph} aria-hidden>
        <Icon name={icon} size={20} />
      </span>
      <div className={styles.text}>
        {title && <p className={styles.title}>{title}</p>}
        {children && <div className={styles.message}>{children}</div>}
      </div>
      {actions && <div className={styles.actions}>{actions}</div>}
    </Tag>
  )
}
