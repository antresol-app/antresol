// «ТВ»: the channel list as the pages keep it (read again every half
// minute and on library changes), the profile's stars (optimistic: the
// star turns at once, comes back if the server refuses), and the clock the
// progress bars read.
import { useCallback, useEffect, useRef, useState } from 'react'
import { errorText } from '../../api/client'
import { getChannels, setChannelFavorite, type ChannelList } from '../../api/channels'
import { locale, useT } from '../../i18n'
import { usePolling } from '../../state/usePolling'
import { useLoad } from '../../state/useLoad'
import { withFavorite } from './model'

/** How often what is on air is read again. */
export const REFRESH_MS = 30_000

/** «Now» for the progress bars, ticking. */
export function useNow(every = REFRESH_MS / 3) {
  const [now, setNow] = useState(() => Date.now())
  usePolling(() => setNow(Date.now()), every, { immediate: false })
  return now
}

/** 21:40 in the interface's language, to the nearest minute (schedule
 * times carry seconds: 21:39:50 is shown as 21:40, where the guide draws it). */
export function clock(t: string | number): string {
  const ms = Math.round(new Date(t).getTime() / 60_000) * 60_000
  return clockFormat().format(ms)
}

// the guide formats thousands of times a frame: one formatter per language, not one per call
let formatter: { lang: string; fmt: Intl.DateTimeFormat } | undefined
function clockFormat(): Intl.DateTimeFormat {
  const lang = locale()
  if (formatter?.lang !== lang) formatter = { lang, fmt: new Intl.DateTimeFormat(lang, { hour: '2-digit', minute: '2-digit' }) }
  return formatter.fmt
}

/** The channel list with stars that turn at once. */
export function useChannelList() {
  const t = useT()
  // brief: the list without the programmes' descriptions (thousands of rows with a playlist)
  const { state, load } = useLoad((signal) => getChannels(signal, false, true), [], {
    message: (e) => errorText(e, t('common.loadFailed')),
    events: ['library.updated'],
  })
  usePolling(() => load(true), REFRESH_MS, { immediate: false })
  // stars set here and not yet confirmed: they win over a list read meanwhile
  const [stars, setStars] = useState<Record<number, boolean>>({})
  const [favError, setFavError] = useState<string | null>(null)
  const pending = useRef(0)
  const toggleFavorite = useCallback(
    (id: number, on: boolean) => {
      setStars((s) => ({ ...s, [id]: on }))
      setFavError(null)
      pending.current++
      setChannelFavorite(id, on).then(
        () => {
          pending.current--
          load(true)
        },
        (e: unknown) => {
          pending.current--
          setStars((s) => ({ ...s, [id]: !on }))
          setFavError(errorText(e, t('tv.favFailed')))
        },
      )
    },
    [load, t],
  )
  const raw: ChannelList | null = state.status === 'ready' ? state.data : null
  // once the server has the list with the star, the local override is moot
  useEffect(() => {
    if (!raw || pending.current > 0) return
    setStars((s) => (Object.keys(s).length ? {} : s))
  }, [raw])
  let data = raw
  if (raw && Object.keys(stars).length) {
    let channels = raw.channels
    for (const [id, on] of Object.entries(stars)) channels = withFavorite(channels, Number(id), on)
    data = { ...raw, channels }
  }
  return { state, data, load, toggleFavorite, favError, clearFavError: () => setFavError(null) }
}
