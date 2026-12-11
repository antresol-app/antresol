// A failure in one line or two where it happened: a save that did not go
// through, a list that did not load inside a sheet. The words are in the
// error colour of small type (`--destructive-text`) and announced to
// assistive tech. A failure that fills a page is `LoadFailed`; a problem the
// viewer should read and answer is a `Notice`. The caller's class sets the
// distance from what is above it.
import type { ReactNode } from 'react'
import styles from './InlineError.module.css'

export interface InlineErrorProps {
  children: ReactNode
  id?: string
  className?: string
}

export function InlineError({ children, id, className }: InlineErrorProps) {
  return (
    <p id={id} role="alert" className={[styles.error, className].filter(Boolean).join(' ')}>
      {children}
    </p>
  )
}
