// The action row of the core title page (/title/:kind/:tmdbId): a TMDB
// title that may not be in the library. «Смотреть ▾» offers the addons'
// `watchWay` item actions (way id `<addonId>:<label>`, useTitleWays:
// `useAvailable` applied, `?way=` run once), the one the profile chose last
// first; the other item actions are the row's round buttons (ActionBar). A
// series whose episode guide knows the next episode plays it. With the
// server's offers (useBestOffer) the button names what it starts and the ▾
// lists them. A kid gets «Попросить» and nothing of an addon.
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useSearchParams } from 'react-router'
import type { ItemDetail as Detail, KidRequestState, SourceChoice, TitleEpisode } from '../api/types'
import { useAddonsSettledFor } from '../addons/registry'
import { useSourceKinds } from '../addons/slots'
import { useAddonWays, type AddonWay } from '../addons/watchWays'
import { ActionBar } from '../components/ActionBar'
import { episodeCode } from '../components/episodes/episodeText'
import { MarkButton } from '../components/MarkButton'
import { RequestButton } from '../components/RequestButton'
import { WatchButton } from '../components/WatchButton'
import type { EpisodeCtx } from '../components/episodes/episodeTypes'
import { useSourceStart } from '../components/episodes/useSourceStart'
import { useEpisodePlayers } from '../components/episodes/useEpisodePlayers'
import { useT } from '../i18n'
import { pickSource } from '../state/pickSource'
import { useSession } from '../state/session'
import { pickWay, useWatchWay, wayId, writeWatchWay } from '../state/watchWay'
import { Notice } from '../ui/Notice'
import { InlineError } from '../ui/InlineError'
import styles from './ItemDetail.module.css'
import { useBestOffer, type BestOfferArgs } from './useBestOffer'

/** The page's episode guide (EpisodeGuide's onLoaded). */
export type TitleGuide = { episodes: TitleEpisode[]; choice: SourceChoice | null } | null | undefined

const NO_EPISODES: TitleEpisode[] = []

/** An episode tapped in the guide, to start as «Смотреть» would. */
export interface TappedEpisode {
  episode: TitleEpisode
  /** What the guide does with it by itself. */
  byGuide: () => void
  /** Counts the taps: each one starts anew. */
  n: number
  /** The source the profile chose did not start (BestOfferArgs.past). */
  past?: boolean
}

const begun = (episodes: TitleEpisode[]) => episodes.some((e) => e.watched || e.positionSec)

/**
 * The episode «Смотреть» plays when the guide is known: the first unwatched
 * one that has a source, of the regular seasons first (specials only when
 * nothing else is left).
 */
export function nextGuideEpisode(episodes: TitleEpisode[]): TitleEpisode | undefined {
  const open = (e: TitleEpisode) => !e.watched && e.sources.length > 0
  return episodes.find((e) => e.season > 0 && open(e)) ?? episodes.find(open)
}

/**
 * The addons' `watchWay` item actions of `item` as ways of «Смотреть ▾» (id
 * `<addonId>:<label>`, labels resolved, `useAvailable` applied: a way whose
 * hook still asks is not offered yet, `pending`); `node` draws the hooks'
 * Hosts, what the ways open and what they say. None for a kid.
 */
export function useAddonWatchWays(item: Detail): { ways: AddonWay[]; node: ReactNode; pending: number } {
  const addon = useAddonWays(item)
  const said = addon.said
  const node = (
    <>
      {addon.node}
      {said?.failed && (
        <InlineError className={styles.acquireError}>{said.text}</InlineError>
      )}
      {said && !said.failed && <Notice tone="accent">{said.text}</Notice>}
    </>
  )
  return { ways: addon.ways, node, pending: addon.pending }
}

/**
 * The one way list of an item's and a title's «Смотреть ▾»: the addons'
 * ways. `?way=<addonId>:<label>` runs that way once, when it is offered (an addon
 * still asking is waited for), and leaves the URL (replace); a way the
 * profile's settled addons do not offer just leaves it. `menu`: keep the ▾
 * drawn, since a way may still come (or came and went): once drawn it stays
 * for the title, so the row never changes its shape. `base`: the ways the
 * button holds before these (a library item's «С сервера»).
 */
export function useTitleWays(item: Detail, base = 0): { ways: AddonWay[]; node: ReactNode; menu: boolean; pending: number } {
  const addon = useAddonWatchWays(item)
  const ways = addon.ways
  const titleKey = `${item.kind}:${item.tmdbId ?? 0}:${item.id}`
  const kept = useRef({ key: titleKey, on: false })
  if (kept.current.key !== titleKey) kept.current = { key: titleKey, on: false }
  const menu = kept.current.on || addon.pending > 0 || base + ways.length > 1
  useLayoutEffect(() => {
    if (menu) kept.current.on = true
  })

  const { user } = useSession()
  const settled = useAddonsSettledFor()
  const known = Boolean(user) && (user?.addons !== true || settled === user?.id)
  const [params, setParams] = useSearchParams()
  const want = params.get('way')
  const done = useRef<string | null>(null)
  useEffect(() => {
    if (!want || done.current === want) return
    const way = ways.find((w) => w.id === wayId(want))
    if (!way && (addon.pending > 0 || !known)) return
    done.current = want
    setParams(
      (p) => {
        const next = new URLSearchParams(p)
        next.delete('way')
        return next
      },
      { replace: true },
    )
    way?.run()
  }, [want, ways, addon.pending, known, setParams])
  return { ways, node: addon.node, menu, pending: addon.pending }
}

export interface TitleActionRowProps {
  /** The title as an item (`id` 0: fromTitle). */
  item: Detail
  tmdbId: number
  /** A kid's title page: «Попросить» in place of every other action. */
  kidRequest?: KidRequestState
  guide?: TitleGuide
  tapped?: TappedEpisode
  /** The tapped episode is being started (its offers are waited for), or no longer is. */
  onStarting?: (busy: boolean) => void
}

export function TitleActionRow({ item, tmdbId, kidRequest, guide, tapped, onStarting }: TitleActionRowProps) {
  const { user } = useSession()
  if (!user) return null
  if (user.isKid)
    return kidRequest ? (
      <div className={styles.acquire}>
        <RequestButton ask={{ kind: item.kind, tmdbId, title: item.title }} state={kidRequest} size="large" />
      </div>
    ) : null
  return <Row item={item} tmdbId={tmdbId} guide={guide} profileId={user.id} tapped={tapped} onStarting={onStarting} />
}

/** Presses «Смотреть» for the tapped episode, once; it stays for what the start leads to (the next stream, «Включить онлайн»). */
function EpisodeStart({ tapped, onStarting, ...offers }: Omit<BestOfferArgs, 'season' | 'episode' | 'today' | 'todayWay' | 'fresh' | 'begunIn' | 'past'> & { tapped: TappedEpisode; onStarting?: (busy: boolean) => void }) {
  const { episode, byGuide } = tapped
  const { press, busy } = useBestOffer({ ...offers, season: episode.season, episode: episode.number, fresh: !episode.positionSec, begunIn: episode.positionFrom, past: tapped.past, today: byGuide })
  const pressed = useRef(false)
  useEffect(() => {
    if (pressed.current) return
    pressed.current = true
    press()
  })
  const told = useRef(onStarting)
  told.current = onStarting
  useEffect(() => {
    told.current?.(busy)
    return () => told.current?.(false)
  }, [busy])
  return null
}

function Row({ item, tmdbId, guide, profileId, tapped, onStarting }: Omit<TitleActionRowProps, 'kidRequest'> & { profileId: number }) {
  const t = useT()
  const addon = useTitleWays(item)
  const remembered = useWatchWay(profileId)
  const series = item.kind === 'series'
  const titleKind: 'series' | 'movie' = series ? 'series' : 'movie'
  // the guide's next episode: «Смотреть» plays it through the addons' kinds'
  // episodeActions (as the guide does)
  const episodes = guide?.episodes ?? NO_EPISODES
  const choice = guide?.choice
  const ctx = useMemo<EpisodeCtx>(() => ({ kind: titleKind, tmdbId, title: item.title, poster: item.poster, episodes, choice }), [titleKind, tmdbId, item.title, item.poster, episodes, choice])
  const players = useEpisodePlayers(ctx)
  const { playerFor, anyPlay } = players
  const { start, starting } = useSourceStart(playerFor)
  const [past, setPast] = useState<TappedEpisode | null>(null)
  const [pastBusy, setPastBusy] = useState(false)
  const { order } = useSourceKinds()
  const guidePlay = anyPlay ? { prefer: players.prefer, other: anyPlay.other } : null
  const nextEp = series && guide && guidePlay ? nextGuideEpisode(guide.episodes) : undefined
  // only among what plays here: with no playable source the next episode is not offered
  const nextSources = nextEp ? players.playable(nextEp.sources) : []
  const next = nextSources.length > 0 ? nextEp : undefined
  const ways = addon.ways
  const playNext = () => {
    if (!next || !guidePlay) return
    const src = pickSource(nextSources, guide?.choice ?? null, guidePlay.prefer, order)
    if (!src) return
    // none in the chosen voice plays: the best stream, before a failure is shown
    const none = () => setPast((was) => ({ episode: next, byGuide: () => void start(next, src, true), n: (was?.n ?? 0) + 1, past: true }))
    void start(next, src, false, guide?.choice ? none : undefined)
  }
  const ids = ways.map((w) => w.id)
  const asked = {
    profileId,
    kind: titleKind,
    tmdbId,
    ways,
    pendingWays: addon.pending,
    guideLoading: series && guide === undefined,
    seen: Boolean(series && guide && begun(guide.episodes)),
    guideChoice: Boolean(guide?.choice),
  }
  const best = useBestOffer({
    ...asked,
    season: next?.season,
    episode: next?.number,
    fresh: Boolean(next && !next.positionSec),
    begunIn: next?.positionFrom,
    todayWay: next ? undefined : ids.length > 0 ? pickWay(remembered, ids) : undefined,
    today: () => (next ? playNext() : ways.find((w) => w.id === current)?.run()),
  })
  // the way the main part runs without offers: this title's own choice, else the profile's
  const current = best.way && ids.includes(best.way) ? best.way : ids.length > 0 ? pickWay(remembered, ids) : ''
  const listed = (other?: () => void) => (best.rows.length > 0 ? { rows: best.rows, other: { label: t('comp.offers.other'), onSelect: other } } : undefined)
  const pressed = { onPress: best.on ? best.press : undefined, detail: best.detail || undefined, loading: best.busy || starting !== null || pastBusy }

  let primary: ReactNode
  if (next && guidePlay) {
    const label = t(next.positionSec ? 'comp.action.resumeEpisode' : 'comp.action.watchEpisode', { code: episodeCode({ seasonNo: next.season, episodeNo: next.number }) })
    primary = (
      <WatchButton
        label={label}
        ways={[{ id: 'next', label, run: playNext }]}
        current="next"
        extra={[{ label: t('episodes.sheet.other'), run: () => guidePlay.other(next) }]}
        offers={listed(() => {
          best.forget()
          guidePlay.other(next)
        })}
        {...pressed}
      />
    )
  } else if (ways.length > 0) {
    // one way: «Озвучка и качество…» opens it; several: it shows them
    const only = ways.length === 1 ? ways[0] : undefined
    primary = (
      <WatchButton
        label={t('comp.action.watch')}
        ways={ways}
        current={current}
        menu={addon.menu}
        offerable={best.on}
        onChoose={(id) => {
          // shared: every other «Смотреть ▾» of the profile follows the choice
          writeWatchWay(profileId, id)
          if (ways.length > 1) best.chooseWay(id)
        }}
        offers={listed(
          only &&
            (() => {
              best.forget()
              only.run()
            }),
        )}
        {...pressed}
      />
    )
  }
  const markable = (item.kind === 'series' || item.kind === 'movie') && tmdbId > 0
  return (
    <div className={styles.acquire}>
      <ActionBar
        item={item}
        onPlay={() => {}}
        primary={primary}
        // the mark is this page's one «Хочу посмотреть»
        watchlistButton={false}
        toggles={markable ? <MarkButton key={`${titleKind}-${tmdbId}`} kind={titleKind} tmdbId={tmdbId} name={item.title} poster={item.poster} /> : null}
      />
      {addon.node}
      {/* the addons' episode players (each Host draws its own sheets) */}
      {players.hosts}
      {past && <EpisodeStart key={`past-${past.n}`} {...asked} tapped={past} onStarting={setPastBusy} />}
      {tapped && <EpisodeStart key={tapped.n} {...asked} tapped={tapped} onStarting={onStarting} />}
    </div>
  )
}
