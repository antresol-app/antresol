// «Смотреть» of a title outside the library with the server's offers: what the
// button says under its label, the list behind its arrow, and what a press
// starts. A row or a way the profile chose by hand for the title wins; a
// title already started goes on as before (today's run), unless that run's way
// has no stream while another one does; else the best offer.
// A press before the answer waits at most 2.5 s, then does today's run (longer,
// while that would start a long fetch and a stream may still come); an
// offer the app started that does not start gives way to the other streams
// (`now`), up to four starts in all, waiting for new ones while answers are
// pending, then to today's run. A row picked by hand says its failure. A series
// whose habitual voice no stream or live offer has says so under the label,
// before the voice that will play (when the press starts a known offer). A
// live offer in that voice (it plays while it downloads) starts even for a
// begun title, and its waiting screen offers a stream instead. An episode of a
// begun series that is not begun itself takes the stream in that voice: the
// guide's own pick knows nothing of it. A begun one goes on with a stream of the
// addon it was begun in, which knows the place.
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { getHome } from '../api/client'
import type { RankedOffer } from '../api/types'
import { useContributions, type WayOffer } from '../addons/registry'
import type { AddonWay } from '../addons/watchWays'
import type { OfferRow } from '../components/WatchButton'
import { useT } from '../i18n'
import { ASK_FOR_MS, offerQuality, offerVoice, playerCaps, useOffers, type OffersAsk } from '../state/offers'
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
  /** The guide plays the episode, and the profile has no place in it yet. */
  fresh?: boolean
  /** The addon the profile began the episode in. */
  begunIn?: string
  /** The guide says the profile has watched in this series. */
  seen: boolean
  /** The profile chose a source of the title in the guide. */
  guideChoice: boolean
  /** The source chosen in the guide did not start, nor another in its voice: any stream does. */
  past?: boolean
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
  /** «4K HDR · Дубляж», «… · «X» пока нет · …»; '' when there is nothing to say. */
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

/** How many streams one press tries. */
const MAX_STARTS = 4

/** How often a press whose streams failed looks for one that has come since. */
const LOOK_AGAIN_MS = 300

/** How long «Включить онлайн» pressed in the player waits for its title page. */
const HAND_OVER_MS = 15_000

interface HandOver {
  key: string
  offer: RankedOffer
  season?: number
  episode?: number
  at: number
}

/** The stream asked for from the player, for the title page it goes back to. */
let handOver: HandOver | null = null

const sameOffer = (a: RankedOffer, b: RankedOffer) => a.addonId === b.addonId && a.ref === b.ref

/** The stream to try after the ones that failed: the best one left, of an
 *  addon that has not failed when it has one as good. */
function nextStream(all: Runnable[], tried: Runnable[]): Runnable | undefined {
  const left = all.filter((r) => r.offer.start === 'now' && !tried.some((x) => sameOffer(x.offer, r.offer)))
  const best = left[0]?.offer.class ?? 0
  return left.find((r) => r.offer.class >= best && !tried.some((x) => x.offer.addonId === r.offer.addonId)) ?? left[0]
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
  const { offers, habit, asking, askNow } = useOffers(a.profileId, ask)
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

  // today's run would only start a long fetch, or find nothing: its way offers
  // no stream (the online way streams, whatever it offers)
  const ofToday = runnable.filter((r) => r.way.id === a.todayWay)
  const offering = a.todayWay !== ONLINE_WAY && a.ways.some((w) => w.id === a.todayWay && w.offerWay)
  const unsure = offering && ofToday.length === 0 && pending
  const todayFetches = ofToday.length > 0 ? ofToday.every((r) => r.offer.start === 'prepare') : offering && !pending

  // the habit's voice as it downloads: unless a stream has that voice too
  const first = runnable[0]
  const liveHabit = first?.offer.habit && first.offer.live && !runnable.some((r) => r.offer.habit && r.offer.start === 'now') ? first : undefined

  const plan = ((): Plan => {
    if (!on) return { type: 'today' }
    if (a.past) {
      const stream = runnable.find((r) => r.offer.start === 'now')
      return stream ? { type: 'offer', run: stream } : pending ? { type: 'wait' } : { type: 'today' }
    }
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
      if (a.begunIn) {
        const same = runnable.filter((r) => r.offer.addonId === a.begunIn)
        const goesOn = same.find((r) => r.offer.start === 'now')
        if (goesOn) return { type: 'offer', run: goesOn }
        if (same.length === 0 && pending && a.ways.some((w) => w.addonId === a.begunIn && w.offerWay)) return { type: 'wait' }
      }
      // while no stream is known, one may still come: the waiting screen's way out
      if (liveHabit) return !stream && pending ? { type: 'wait', run: liveHabit } : { type: 'offer', run: liveHabit }
      const inVoice = a.fresh ? runnable.find((r) => r.offer.habit && r.offer.start === 'now') : undefined
      if (inVoice) return { type: 'offer', run: inVoice }
      // no answer yet: whether there is a habit is not known
      if (a.fresh && pending && !habit && offers.length === 0) return { type: 'wait' }
      // the habit's voice may still come
      if (habit?.here && pending && !runnable.some((r) => r.offer.habit)) return { type: 'wait' }
      if (stream && todayFetches) return { type: 'offer', run: stream }
      // its way may still offer a stream; what streams already is not lost
      return unsure ? { type: 'wait', run: stream } : { type: 'today' }
    }
    const best = runnable[0]
    if (!best) return pending ? { type: 'wait' } : { type: 'today' }
    // a long fetch does not start by itself while a stream may still come
    if (best.offer.start === 'prepare' && pending) return { type: 'wait', run: best }
    return { type: 'offer', run: best }
  })()

  // what the callbacks read when they run, not when they were made
  const latest = useRef({ plan, runnable, todayFetches, noneOfToday: offering && ofToday.length === 0, pending, today: a.today, season: a.season, episode: a.episode })
  latest.current = { plan, runnable, todayFetches, noneOfToday: offering && ofToday.length === 0, pending, today: a.today, season: a.season, episode: a.episode }
  const alive = useRef(true)
  useEffect(() => {
    alive.current = true
    return () => {
      alive.current = false
    }
  }, [])

  const [starting, setStarting] = useState(false)
  const navigate = useNavigate()
  const titleKey = `${a.profileId}:${a.kind}:${a.tmdbId}`
  // byHand: the row the viewer picked, which says its failure; a start the app
  // made gives way to the other streams by itself, never to a long fetch
  const start = useCallback(async (first: Runnable, byHand = false, at?: { season?: number; episode?: number }) => {
    const { season, episode } = at ?? latest.current
    // a slow start in the habit's voice: the best stream is offered beside it
    const instead = (run: Runnable): WayOffer['instead'] => {
      if (run.offer.start !== 'prepare' || !run.offer.live || !run.offer.habit) return undefined
      const other = latest.current.runnable.find((r) => r.offer.start === 'now')
      if (!other) return undefined
      const voice = offerVoice(other.offer)
      return {
        label: [t('comp.offers.playOnline'), voice].filter(Boolean).join(' · '),
        ...(voice ? { voice } : {}),
        start: () => {
          if (alive.current) return void start(other, true, { season, episode })
          // pressed in the player: the title page starts it
          handOver = { key: titleKey, offer: other.offer, season, episode, at: Date.now() }
          navigate(-1)
        },
      }
    }
    const go = (run: Runnable, report?: boolean) => {
      const { offer, way } = run
      const out = instead(run)
      return way.start({ way: offer.way, ref: offer.ref, voice: offer.voice, season, episode, caps: playerCaps(), byHand, ...(out ? { instead: out } : {}) }, report)
    }
    setStarting(true)
    try {
      const tried: Runnable[] = []
      const until = Date.now() + ASK_FOR_MS
      // the next stream to try: with none left, one may still come
      const next = async () => {
        if (tried.length >= MAX_STARTS) return undefined
        for (;;) {
          const run = nextStream(latest.current.runnable, tried)
          if (run || !latest.current.pending || !alive.current || Date.now() >= until) return run
          await new Promise((done) => window.setTimeout(done, LOOK_AGAIN_MS))
        }
      }
      for (let run: Runnable | undefined = first; run; run = await next()) {
        try {
          return await go(run, byHand)
        } catch {
          if (!alive.current || byHand) return
          tried.push(run)
        }
      }
      if (!alive.current) return
      // a way that offered nothing would only start a long search
      if (first.offer.start === 'now' && (latest.current.todayFetches || latest.current.noneOfToday)) await go(first, true).catch(() => {}) // says its failure
      else latest.current.today()
    } finally {
      if (alive.current) setStarting(false)
    }
  }, [t, titleKey, navigate])

  // back from the player with «Включить онлайн»: start it once its way is here
  useEffect(() => {
    const h = handOver
    if (!h || h.key !== titleKey) return
    if (Date.now() - h.at > HAND_OVER_MS) {
      handOver = null
      return
    }
    const way = a.ways.find((w) => w.addonId === h.offer.addonId && w.offerWay === h.offer.way)
    if (!way) return
    handOver = null
    void start({ offer: h.offer, way }, true, h)
  })

  const act = useCallback(
    (p: Plan) => {
      if (p.type === 'today') latest.current.today()
      else {
        // a wait that ended with nothing to start: today's run, unless that would only fetch while something streams
        const { runnable, todayFetches, noneOfToday } = latest.current
        const run = p.run ?? (todayFetches || noneOfToday ? runnable.find((r) => r.offer.start === 'now') : undefined)
        if (run) void start(run)
        else latest.current.today()
      }
    },
    [start],
  )

  // a press now would start a long fetch, or a way that may find nothing, while
  // a stream may still come: it waits on, for as long as the server is asked
  const soFar = plan.type === 'wait' ? plan.run : undefined
  const holdOn = plan.type === 'wait' && pending && (soFar ? soFar.offer.start === 'prepare' && soFar !== liveHabit : offering)

  const [pressed, setPressed] = useState(false)
  const [waited, setWaited] = useState<'' | 'long' | 'enough'>('')
  useEffect(() => {
    setWaited('')
    if (!pressed) return
    const long = window.setTimeout(() => setWaited('long'), PLAY_WAITS_MS)
    const enough = window.setTimeout(() => setWaited('enough'), ASK_FOR_MS)
    return () => {
      window.clearTimeout(long)
      window.clearTimeout(enough)
    }
  }, [pressed])
  useEffect(() => {
    if (!pressed || (plan.type === 'wait' && (!waited || (holdOn && waited === 'long')))) return
    setPressed(false)
    act(latest.current.plan)
  }, [pressed, waited, holdOn, plan.type, act])

  const press = () => {
    if (plan.type !== 'wait') return act(plan)
    setPressed(true)
    askNow()
  }

  const shown = plan.type === 'offer' || plan.type === 'wait' ? plan.run?.offer : undefined
  // the habit is not here: said in the sound's place, with the sound that will play
  const lacking = habit && !habit.here && !shown?.habit ? t('comp.offers.noHabit', { voice: habit.voice }) : ''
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
        setPressed(false)
        remember({ offer: offerChoice(run.offer) })
        void start(run, true)
      },
    })
  }

  return {
    on,
    press,
    busy: pressed || starting,
    detail: pressed && waited ? t('comp.offers.searching') : [shown ? offerQuality(shown) : '', lacking, shown ? offerVoice(shown) : ''].filter(Boolean).join(' · '),
    rows,
    forget: () => remember(null),
    chooseWay: (way) => {
      setPressed(false)
      remember({ way })
    },
    way: choice?.way ?? null,
  }
}
