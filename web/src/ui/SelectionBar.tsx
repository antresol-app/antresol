// The bar over a list in select mode (iOS Mail's and Photos' «Выбрать»): the
// box that picks every row — «Выбрать все (N)», the dash while only some are
// picked — and «Готово» at the trailing end, which leaves select mode. The
// rows carry their own boxes (`ListRow leading={<Checkbox …/>}`), and what is
// done with the picked rows is one primary button at the bottom (a large
// Sheet's action: «Отпустить (3)»). The way into select mode is the caller's
// («Выбрать», a secondary button where this bar will stand).
import { Button } from './Button'
import { Checkbox } from './Checkbox'
import styles from './SelectionBar.module.css'

export interface SelectionBarProps {
  /** «Выбрать все (N)»: the box's label, with how many rows it picks. */
  label: string
  /** How many rows can be picked, and how many are. */
  total: number
  picked: number
  /** The box: true picks every row, false none. */
  onAll: (on: boolean) => void
  /** «Готово»: leaves select mode. */
  doneLabel: string
  onDone: () => void
  disabled?: boolean
  className?: string
}

export function SelectionBar({ label, total, picked, onAll, doneLabel, onDone, disabled, className }: SelectionBarProps) {
  const all = total > 0 && picked >= total
  return (
    <div className={[styles.bar, className].filter(Boolean).join(' ')} role="toolbar" aria-label={label}>
      <Checkbox label={label} checked={all} indeterminate={picked > 0 && !all} onChange={onAll} disabled={disabled || total === 0} />
      <Button variant="link" className={styles.done} onClick={onDone} disabled={disabled}>
        {doneLabel}
      </Button>
    </div>
  )
}
