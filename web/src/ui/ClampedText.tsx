// A long text in a short place (a failed job's error under its row): one or
// two lines, cut with an ellipsis, and «Подробнее» after them when they are
// cut, which opens the whole text in a sheet. As iOS keeps a row's subtitle
// to a line or two and puts the rest behind a disclosure. The cut is measured
// (and again when the width changes), so a short text shows whole with no
// button.
import { useLayoutEffect, useRef, useState } from 'react'
import { useT } from '../i18n'
import { Sheet } from './Sheet'
import styles from './ClampedText.module.css'

export function ClampedText({ text, title, lines = 2, mono, className }: {
  text: string
  /** The sheet's title (the row's name). */
  title: string
  lines?: 1 | 2
  /** The whole text in the sheet is set in the monospaced face (a log line, an error). */
  mono?: boolean
  className?: string
}) {
  const t = useT()
  const ref = useRef<HTMLSpanElement>(null)
  const [cut, setCut] = useState(false)
  const [open, setOpen] = useState(false)
  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    const measure = () => setCut(el.scrollHeight > el.clientHeight + 1)
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [text, lines])
  return (
    <>
      <span ref={ref} className={[styles.clamp, lines === 1 ? styles.one : styles.two, className].filter(Boolean).join(' ')}>
        {text}
      </span>
      {cut && (
        <button type="button" className={styles.more} onClick={() => setOpen(true)}>
          {t('common.details')}
        </button>
      )}
      {open && <TextSheet title={title} text={text} mono={mono} onClose={() => setOpen(false)} />}
    </>
  )
}

/** A long text whole in a sheet of its own, behind «Подробнее» (here, or a page's own `ListLinkRow`). */
export function TextSheet({ title, text, mono, onClose }: { title: string; text: string; mono?: boolean; onClose: () => void }) {
  const t = useT()
  return (
    <Sheet title={title} role="dialog" size="wide" onCancel={onClose} closeButton={false} actions={[{ label: t('common.done'), kind: 'primary', run: onClose }]}>
      <p className={[styles.full, mono ? styles.mono : ''].filter(Boolean).join(' ')}>{text}</p>
    </Sheet>
  )
}
