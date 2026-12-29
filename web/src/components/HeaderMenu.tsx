// A phone's «⋯» at the corner of a page's header, beside the cover (as the
// Music app has it): everything that is not one of the page's main capsules,
// «Удалить…» last. The header (the cover's parent) is its positioned block.
import type { ReactNode } from 'react'
import { IconButton } from '../ui/IconButton'
import { Menu, MenuItem, MenuSeparator } from '../ui/Menu'
import { Icon } from './Icon'
import { useT } from '../i18n'
import styles from './HeaderMenu.module.css'

export function HeaderMenu({
  label,
  onDelete,
  children,
}: {
  /** The menu's name: «Действия: …». */
  label: string
  /** Asks before it deletes; without it there is no «Удалить…». */
  onDelete?: () => void
  /** The items over «Удалить…». */
  children?: (close: (focus?: boolean) => void) => ReactNode
}) {
  const t = useT()
  if (!children && !onDelete) return null
  return (
    <div className={styles.corner}>
      <Menu label={label} placement="bottom-end" trigger={(p) => <IconButton {...p} icon="ellipsis" label={label} />}>
        {(close) => (
          <>
            {children?.(close)}
            {children && onDelete && <MenuSeparator />}
            {onDelete && <MenuItem destructive icon={<Icon name="trash" size={16} />} label={t('comp.delete.menu')} onSelect={() => (close(false), onDelete())} />}
          </>
        )}
      </Menu>
    </div>
  )
}
