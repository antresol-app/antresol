// «Смотреть» of a title outside the library with the server's offers: what the
// button says under its label, the list behind its arrow, and what a press
// starts. A row or a way the profile chose by hand for the title wins; a
// title already started goes on as before (today's run), unless that run's way
// has only a long fetch while something streams; else the best offer.
// A press before the answer waits at most 2.5 s, then does today's run; an
// offer the app started that does not start gives way to another stream
// (`now`) once, then to today's. A row picked by hand says its failure.
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { getHome } from '../api/client'
import type { RankedOffer } from '../api/types'
import { useContributions } from '../addons/registry'
import type { AddonWay } from '../addons/watchWays'
import type { OfferRow } from '../components/WatchButton'
import { useT } from '../i18n'
import { offerQuality, offerVoice, playerCaps, useOffers, type OffersAsk } from '../state/offers'
import { findOffer, offerChoice, readTitleChoice, writeTitleChoice } from '../state/titleChoice'
import { ONLINE_WAY, type WayId } from '../state/watchWay'

/** The longest a press waits for the offers. */
export const PLAY_WAITS_MS = 2500

export interface BestOfferArgs {
  profileId: number
  kind: 'movie' | 'series'
  tmdbId: number
  /** The ways of «Смотреть ▾» offered now, and how many may still come. */
  ways: AddonWay[]
  pendingWays: number
  /** The episode the button names (a series'). */
  season?: number
  episode?: number
  /** A series' guide is not there yet, so the episode is not known. */
  guideLoading: boolean
  /** The guide says the profile has watched in this series. */
  seen: boolean
  /** The profile chose a source of the title in the guide. */
  guideChoice: boolean
  /** What «Смотреть» does without offers. */
  today: () => void
  /** The way `today` runs (none: it plays an episode the guide knows). */
  todayWay?: WayId
}

export interface BestOffer {
  /** A press goes through `press` (some way here can start an offer). */
  on: boolean
  press: () => void
  /** A press waits for the offers, or an offer is being started. */
  busy: boolean
  /** «4K HDR · Дубляж»; '' when the press does not start a known offer. */
  detail: string
  rows: OfferRow[]
  /** The row chosen before is not the choice any more. */
  forget: () => void
  /** A way was chosen by hand for this title. */
  chooseWay: (id: WayId) => void
  /** The way chosen by hand for this title. */
  way: WayId | null
}

interface Runnable {
  offer: RankedOffer
  way: AddonWay
}

type Plan = { type: 'offer'; run: Runnable } | { type: 'today' } | { type: 'wait'; run?: Runnable }

/** Whether «Продолжить» holds the title (undefined while the server is asked). */
function useInContinue(on: boolean, kind: string, tmdbId: number): boolean | undefined {
  const key = `${kind}:${tmdbId}`
  const [found, setFound] = useState<{ key: string; on: boolean } | null>(null)
  useEffect(() => {
    if (!on) return
    const ac = new AbortController()
    getHome(ac.signal).then(
      (h) => {
        const cards = h?.shelves?.find((s) => s.id === 'continue')?.cards ?? []
        setFound({ key, on: cards.some((c) => c.tmdbKind === kind && c.tmdbId === tmdbId) })
      },
      () => !ac.signal.aborted && setFound({ key, on: false }),
    )
    return () => ac.abort()
  }, [on, key, kind, tmdbId])
  return found?.key === key ? found.on : undefined
}

export function useBestOffer(a: BestOfferArgs): BestOffer {
  const t = useT()
  const actions = useContributions('itemActions')
  const on = actions.some((x) => x.watchWay && x.offerWay)

  const ask: OffersAsk | null = on && !a.guideLoading ? { kind: a.kind, tmdbId: a.tmdbId, season: a.season, episode: a.episode } : null
  const { offers, asking, askNow } = useOffers(a.profileId, ask)
  const home = useInContinue(on && !a.seen, a.kind, a.tmdbId)
  const started = a.seen ? true : home

  const runnable: Runnable[] = offers.flatMap((offer) => {
    const way = a.ways.find((w) => w.addonId === offer.addonId && w.offerWay === offer.way)
    return way ? [{ offer, way }] : []
  })
  // an offer of an addon whose way still asks whether it is offered may join
  const pending = a.guideLoading || asking || (a.pendingWays > 0 && runnable.length < offers.length)

  const [version, setVersion] = useState(0)
  const choice = useMemo(() => {
    void version
    void a.guideChoice
    return readTitleChoice(a.profileId, a.kind, a.tmdbId)
  }, [a.profileId, a.kind, a.tmdbId, a.guideChoice, version])
  const remember = useCallback(
    (c: Parameters<typeof writeTitleChoice>[3]) => {
      writeTitleChoice(a.profileId, a.kind, a.tmdbId, c)
      setVersion((v) => v + 1)
    },
    [a.profileId, a.kind, a.tmdbId],
  )

  // today's run would only start a long fetch
  const ofToday = runnable.filter((r) => r.way.id === a.todayWay)
  const todayFetches = ofToday.length > 0 && ofToday.every((r) => r.offer.start === 'prepare')

  const plan = ((): Plan => {
    if (!on) return { type: 'today' }
    if (choice?.offer) {
      const found = findOffer(
        runnable.map((r) => r.offer),
        choice.offer,
      )
      const run = runnable.find((r) => r.offer === found)
      if (run) return { type: 'offer', run }
      return pending ? { type: 'wait' } : { type: 'today' }
    }
    if (choice?.way || a.guideChoice) return { type: 'today' }
    if (started === undefined) return { type: 'wait' }
    if (started) {
      const stream = runnable.find((r) => r.offer.start === 'now')
      if (stream && todayFetches) return { type: 'offer', run: stream }
      // the online way streams; what another one does its offers say
      const unsure = a.todayWay !== ONLINE_WAY && a.ways.some((w) => w.id === a.todayWay && w.offerWay) && !runnable.some((r) => r.way.id === a.todayWay)
      return pending && unsure ? { type: 'wait' } : { type: 'today' }
    }
    const best = runnable[0]
    if (!best) return pending ? { type: 'wait' } : { type: 'today' }
    // a long fetch does not start by itself while a stream may still come
    if (best.offer.start === 'prepare' && pending) return { type: 'wait', run: best }
    return { type: 'offer', run: best }
  })()

  // what the callbacks read when they run, not when they were made
  const latest = useRef({ plan, runnable, todayFetches, today: a.today, season: a.season, episode: a.episode })
  latest.current = { plan, runnable, todayFetches, today: a.today, season: a.season, episode: a.episode }
  const alive = useRef(true)
  useEffect(() => {
    alive.current = true
    return () => {
      alive.current = false
    }
  }, [])

  const [starting, setStarting] = useState(false)
  // byHand: the row the viewer picked, which says its failure; a start the app
  // made gives way to another stream by itself, never to a long fetch
  const start = useCallback(async (first: Runnable, byHand = false) => {
    const go = ({ offer, way }: Runnable, report?: boolean) =>
      way.start({ way: offer.way, ref: offer.ref, voice: offer.voice, season: latest.current.season, episode: latest.current.episode, caps: playerCaps() }, report)
    setStarting(true)
    try {
      await go(first, byHand)
    } catch {
      if (!alive.current || byHand) return
      const next = latest.current.runnable.find(
        (r) => r.offer.start === 'now' && !(r.offer.addonId === first.offer.addonId && r.offer.ref === first.offer.ref),
      )
      try {
        if (!next) throw new Error('no other offer')
        await go(next)
      } catch {
        if (!alive.current) return
        if (first.offer.start === 'now' && latest.current.todayFetches) await go(first, true).catch(() => {}) // says its failure
        else latest.current.today()
      }
    } finally {
      if (alive.current) setStarting(false)
    }
  }, [])

  const act = useCallback(
    (p: Plan) => {
      if (p.type === 'today') latest.current.today()
      else if (p.run) void start(p.run)
      else latest.current.today()
    },
    [start],
  )

  const [pressed, setPressed] = useState(false)
  useEffect(() => {
    if (!pressed) return
    const timer = window.setTimeout(() => {
      setPressed(false)
      act(latest.current.plan)
    }, PLAY_WAITS_MS)
    return () => window.clearTimeout(timer)
  }, [pressed, act])
  useEffect(() => {
    if (!pressed || plan.type === 'wait') return
    setPressed(false)
    act(latest.current.plan)
  }, [pressed, plan.type, act])

  const press = () => {
    if (plan.type !== 'wait') return act(plan)
    setPressed(true)
    askNow()
  }

  const shown = plan.type === 'offer' || plan.type === 'wait' ? plan.run?.offer : undefined
  const words = (o: RankedOffer) => ({
    quality: offerQuality(o),
    sound: offerVoice(o),
    source: o.start === 'prepare' ? t('comp.offers.prepare') : o.label,
  })
  const keyOf = (o: RankedOffer) => [o.addonId, ...Object.values(words(o))].join('\n')
  const rows: OfferRow[] = []
  // two offers that read the same are one row (the first; the other stays the next to try)
  for (const run of runnable) {
    const key = keyOf(run.offer)
    if (rows.some((r) => r.key === key)) continue
    rows.push({
      key,
      ...words(run.offer),
      checked: shown !== undefined && keyOf(shown) === key,
      onSelect: () => {
        remember({ offer: offerChoice(run.offer) })
        void start(run, true)
      },
    })
  }

  return {
    on,
    press,
    busy: pressed || starting,
    detail: shown ? [offerQuality(shown), offerVoice(shown)].filter(Boolean).join(' · ') : '',
    rows,
    forget: () => remember(null),
    chooseWay: (way) => remember({ way }),
    way: choice?.way ?? null,
  }
}
