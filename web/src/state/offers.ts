// The server's offers for a title outside the library (POST
// /api/title/{kind}/{tmdbId}/offers): what this browser says it plays, the
// asking (0.8 s after the page opened, again every 1.5 s while the answer says
// `more`, at most 20 s of the page being visible; kept 5 minutes), and the
// words of an offer.
import { useCallback, useEffect, useRef, useState } from 'react'
import { getTitleOffers } from '../api/client'
import type { ClientCaps, OfferCaps, Quality, RankedOffer, VoiceHabit } from '../api/types'
import { t } from '../i18n'
import { withDataSaver } from '../player/dataSaver'
import { savedQuality } from '../player/QualityMenu'
import { languageName } from '../player/timeline'
import { detectCaps } from '../player/useCaps'

export const ASK_AFTER_MS = 800
export const ASK_EVERY_MS = 1500
export const ASK_FOR_MS = 20_000
export const KEEP_MS = 5 * 60_000

/** The caps the player would send to play on this device now. */
export function playerCaps(): ClientCaps {
  return withDataSaver(detectCaps())
}

const QUALITY_HEIGHT: Partial<Record<Quality, number>> = { '1080': 1080, '720': 720, '480': 480 }

/** Whether the screen shows HDR; undefined where the browser cannot be asked. */
function screenHdr(): boolean | undefined {
  if (typeof window.matchMedia !== 'function') return undefined
  const high = window.matchMedia('(dynamic-range: high)').matches
  // a browser that knows the query matches one of the two
  return high || window.matchMedia('(dynamic-range: standard)').matches ? high : undefined
}

/**
 * ways.offers' caps: the player's codecs and Dolby Vision profiles, the lower
 * of its own height limit and the quality menu's, and whether the screen shows
 * HDR. HEVC in MPEG-TS, which the player does not detect, is left unsaid.
 */
export function offerCaps(caps: ClientCaps = playerCaps(), quality: Quality = savedQuality()): OfferCaps {
  const limits = [caps.maxHeight, QUALITY_HEIGHT[quality]].filter((h): h is number => Boolean(h))
  const hdr = screenHdr()
  return {
    videoCodecs: caps.videoCodecs,
    ...(hdr === undefined ? {} : { hdr }),
    ...(caps.dvProfiles ? { dvProfiles: caps.dvProfiles } : {}),
    ...(limits.length > 0 ? { maxHeight: Math.min(...limits) } : {}),
  }
}

export interface OffersAsk {
  kind: 'movie' | 'series'
  tmdbId: number
  season?: number
  episode?: number
}

interface Kept {
  offers: RankedOffer[]
  habit?: VoiceHabit
  more: boolean
  at: number
}

const kept = new Map<string, Kept>()
const MAX_KEPT = 50

function keep(key: string, v: Kept) {
  kept.delete(key)
  kept.set(key, v)
  if (kept.size > MAX_KEPT) kept.delete(kept.keys().next().value!)
}

const fresh = (key: string): Kept | undefined => {
  const v = kept.get(key)
  return v && Date.now() - v.at < KEEP_MS ? v : undefined
}

export function resetOffersForTests() {
  kept.clear()
}

const NONE: RankedOffer[] = []

export interface Offers {
  /** The latest answer, best first. */
  offers: RankedOffer[]
  /** The series' habitual voice as the latest answer says it. */
  habit?: VoiceHabit
  /** An answer may still come or grow. */
  asking: boolean
  /** Ask at once if nothing was asked yet, without the wait after the page opened (Play was pressed). */
  askNow: () => void
}

/** The offers of `ask` (null: nothing is asked) for the profile. */
export function useOffers(profileId: number, ask: OffersAsk | null): Offers {
  const opened = useRef(Date.now())
  const key = ask ? `${profileId}:${ask.kind}:${ask.tmdbId}:${ask.season ?? 0}:${ask.episode ?? 0}:${JSON.stringify(offerCaps())}` : ''
  const [state, setState] = useState<{ key: string; offers: RankedOffer[]; habit?: VoiceHabit; asking: boolean }>({ key: '', offers: NONE, asking: false })
  const now = useRef<() => void>(() => {})
  const latest = useRef(ask)
  latest.current = ask

  useEffect(() => {
    const what = latest.current
    if (!key || !what) return
    const cached = fresh(key)
    setState({ key, offers: cached?.offers ?? NONE, habit: cached?.habit, asking: !cached || cached.more })
    const ac = new AbortController()
    let timer: number | undefined
    let out = false
    let over = Boolean(cached && !cached.more)
    // the time asked for so far counts only while the page is visible
    let since = 0
    let spent = 0
    const used = () => spent + (since ? Date.now() - since : 0)

    const run = async () => {
      window.clearTimeout(timer)
      timer = undefined
      if (ac.signal.aborted || out || over || document.hidden) return
      since ||= Date.now()
      out = true
      try {
        const a = await getTitleOffers(what.kind, what.tmdbId, { caps: offerCaps(), season: what.season, episode: what.episode }, ac.signal)
        const offers = Array.isArray(a?.offers) ? a.offers : NONE
        const habit = typeof a?.habit?.voice === 'string' && a.habit.voice ? a.habit : undefined
        keep(key, { offers, habit, more: a?.more === true, at: Date.now() })
        over = a?.more !== true || used() >= ASK_FOR_MS
        setState({ key, offers, habit, asking: !over })
        if (!over) timer = window.setTimeout(() => void run(), ASK_EVERY_MS)
      } catch {
        if (ac.signal.aborted) return
        over = true // an older answer stands; else Play does what it does without offers
        setState((s) => ({ ...s, asking: false }))
      } finally {
        out = false
      }
    }
    const wait = () => {
      if (!over) timer = window.setTimeout(() => void run(), Math.max(0, ASK_AFTER_MS - (Date.now() - opened.current)))
    }
    const visibility = () => {
      if (document.hidden) {
        spent = used()
        since = 0
        window.clearTimeout(timer)
        return
      }
      // a page shown again after the answer went stale asks anew
      if (over && !fresh(key)) {
        over = false
        spent = 0
      }
      void run()
    }
    now.current = () => {
      if (timer !== undefined && !since) void run()
    }
    wait()
    document.addEventListener('visibilitychange', visibility)
    return () => {
      ac.abort()
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', visibility)
      now.current = () => {}
    }
  }, [key])

  const askNow = useCallback(() => now.current(), [])
  const mine = key !== '' && state.key === key
  return { offers: mine ? state.offers : NONE, habit: mine ? state.habit : undefined, asking: key !== '' && (!mine || state.asking), askNow }
}

const CLASS_NAMES: Record<number, string> = { 2160: '4K', 1440: '1440p', 1080: '1080p', 720: '720p', 480: '480p' }

/** «4K HDR», «1080p», «4K Dolby Vision»; '' when neither is known. */
export function offerQuality(o: RankedOffer): string {
  return [CLASS_NAMES[o.class], o.dv ? 'Dolby Vision' : o.hdr ? 'HDR' : ''].filter(Boolean).join(' ')
}

/** The sound of an offer as a person reads it: its name, else its studio, kind or language; '' when unknown. */
export function offerVoice(o: RankedOffer): string {
  if (o.voice) return o.voice
  if (o.original) return t('comp.offers.original')
  if (o.studio) return o.studio
  if (o.dub) return t(`comp.offers.${o.dub}`)
  return o.voiceLang ? languageName(o.voiceLang) : ''
}
