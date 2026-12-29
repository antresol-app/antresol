// «Сейчас играет» open over a page is an entry of the history: «Назад» (a
// phone's gesture too) closes the player and stays on the page, instead of
// closing it and leaving the page as well.
import { useCallback, useRef } from 'react'
import { useLocation, useNavigate } from 'react-router'

type Entry = { fullPlayer?: boolean } | null

export function useFullPlayer() {
  const location = useLocation()
  const navigate = useNavigate()
  const full = Boolean((location.state as Entry)?.fullPlayer)
  const latest = useRef(location)
  latest.current = location
  // the entry already left: a second «close» before the page is drawn must not step back twice
  const left = useRef('')

  const openFull = useCallback(() => {
    const at = latest.current
    if ((at.state as Entry)?.fullPlayer) return
    left.current = ''
    navigate({ pathname: at.pathname, search: at.search, hash: at.hash }, { state: { ...(at.state as object | null), fullPlayer: true } })
  }, [navigate])
  const closeFull = useCallback(() => {
    const at = latest.current
    if (!(at.state as Entry)?.fullPlayer || left.current === at.key) return
    left.current = at.key
    navigate(-1)
  }, [navigate])

  return { full, openFull, closeFull }
}
