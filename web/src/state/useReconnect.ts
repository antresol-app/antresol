// A page that did not load tries again by itself once the way to the server is
// back: the network returns (`online`), or the server's event stream connects
// anew after being lost (a restart).
import { useEffect, useRef } from 'react'
import { onEvents } from '../api/events'

/** `again` is called each time the way comes back; undefined while there is nothing to retry. */
export function useReconnect(again: (() => void) | undefined) {
  const latest = useRef(again)
  latest.current = again
  const on = again !== undefined
  useEffect(() => {
    if (!on) return
    const back = () => latest.current?.()
    window.addEventListener('online', back)
    const off = onEvents((e) => {
      if ((e.data as { again?: boolean }).again) back()
    }, ['open'])
    return () => {
      window.removeEventListener('online', back)
      off()
    }
  }, [on])
}
