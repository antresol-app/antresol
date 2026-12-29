// A page whose data did not load: the kit's empty state with the server's
// message and a retry, which also happens by itself when the connection comes
// back (state/useReconnect). `inset`: the page has no gutters of its own.
//   icon     the glyph (the cloud by default; the item's own for a page that opens one)
//   as       the heading's level (h2; h1 when it is the page's only heading)
//   actions  in place of the retry button («К книгам» when the item is gone)
import type { ReactNode } from 'react'
import { useReconnect } from '../state/useReconnect'
import { Button } from '../ui/Button'
import { EmptyState } from '../ui/EmptyState'
import { Icon, type IconName } from './Icon'

export function LoadFailed({
  title,
  message,
  retry,
  onRetry,
  inset,
  icon = 'cloud',
  as,
  actions,
}: {
  title: string
  message?: string
  retry?: string
  onRetry?: () => void
  inset?: boolean
  icon?: IconName
  as?: 'h1' | 'h2' | 'h3'
  actions?: ReactNode
}) {
  useReconnect(onRetry)
  return (
    <EmptyState
      role="alert"
      as={as}
      inset={inset}
      icon={<Icon name={icon} size={44} strokeWidth={1.5} />}
      title={title}
      hint={message}
      actions={
        actions ??
        (onRetry && (
          <Button variant="secondary" onClick={onRetry}>
            {retry}
          </Button>
        ))
      }
    />
  )
}
