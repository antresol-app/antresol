// Episode-first guide of a series: the season selector over a rail of episode
// tiles (the rail and the tile of components/EpisodeList), each with what the
// profile watched of it and the sources it can be watched from (disk, an
// addon's kinds). A tap plays the profile's remembered source, else the best
// one (of the kinds the players prefer, when they say). A library source plays
// here, any other kind through the addon whose episodeActions declare it
// (useEpisodeActions); a long press, a right-click or the tile's button opens
// the source sheet. Renders nothing when the server has no guide for the
// title: the caller keeps its own UI then. An anime series that TMDB lists as
// one long season comes with the anime's own seasons: a «Вид» switch above the
// season selector groups the same episodes «Как в релизах» (the default,
// remembered per title) or «Как в TMDB».
import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { getSourceChoice, getTitleEpisodes, putSourceChoice } from '../../api/client'
import type { EpisodeSource, FamilyMember, SourceChoice, TitleEpisode, TitleEpisodes } from '../../api/types'
import type { EpisodeCtx, EpisodeDownload } from './episodeTypes'
import { clock, humanMinutes } from '../../player/timeline'
import { locale, useLang, useT } from '../../i18n'
import { useSourceKinds } from '../../addons/slots'
import { readEpisodeView, writeEpisodeView } from '../../state/episodeView'
import { useSession } from '../../state/session'
import { writeTitleChoice } from '../../state/titleChoice'
import { useSourceStart } from './useSourceStart'
import { bestSource, choiceOf, groupSources, pickSource } from '../../state/pickSource'
import { SegmentedControl } from '../../ui/SegmentedControl'
import { useLongPress } from '../../ui/useLongPress'
import { EpisodeRail, EpisodeTile } from '../EpisodeList'
import { tileFacesLabel } from '../FamilyProgress'
import { episodeTitle, seasonLabel } from './episodeText'
import { useEpisodePlayers } from './useEpisodePlayers'
import { SourceSheet } from './SourceSheet'
import { hasReleasedView, releasedSeasons, tmdbSeasons, type GuideSeason, type GuideView } from './animeSeasons'

export interface EpisodeGuideProps {
  kind: 'series' | 'movie'
  tmdbId: number
  title: string
  poster?: string
  /** The episode the page's «Смотреть» starts: «Далее», and its season opens. */
  upNext?: { season: number; number: number }
  /** «Семья»: who of the other profiles is on which episode (their faces on its tile). */
  family?: FamilyMember[]
  /** Changes when the page read the title again: the guide asks again, what it shows staying meanwhile. */
  stamp?: unknown
  /**
   * The page starts a tapped episode itself (the server's best offer, the
   * habitual voice); `byGuide` is the guide's own pick. Asked for an episode
   * that has no file here, while the profile has chosen no source by hand;
   * and, with `past`, when the chosen one did not start: any other does.
   */
  onStart?: (ep: TitleEpisode, byGuide: () => void, past?: boolean) => void
  /** That episode is on its way: its tile says so. */
  starting?: TitleEpisode
  onPlayLibrary?: (itemId: number, fileId: number) => void
  /** «На устройство» of a library source (fileId 0: the item's file); no row without it. */
  onDownloadLibrary?: (itemId: number, fileId: number) => void
  /**
   * The guide once known, and again when the choice changes: null when the
   * server has none for the title (404, empty or failed), so the caller
   * can keep its own UI.
   */
  onLoaded?: (guide: { episodes: TitleEpisode[]; choice: SourceChoice | null } | null) => void
}

const NO_EPISODES: TitleEpisode[] = []

const today = () => {
  const d = new Date()
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}
const isUpcoming = (e: TitleEpisode) => e.sources.length === 0 && e.airDate > today()

/**
 * The episode to watch next: the page's own while it is unwatched, else the
 * one under way, else the first not seen — a special only when nothing else is.
 */
function nextOf(episodes: TitleEpisode[], upNext?: { season: number; number: number }): TitleEpisode | undefined {
  const open = (e: TitleEpisode) => !e.watched && !isUpcoming(e)
  const hinted = upNext && episodes.find((e) => e.season === upNext.season && e.number === upNext.number)
  if (hinted && open(hinted)) return hinted
  const regular = episodes.filter((e) => e.season > 0 && open(e))
  return regular.find((e) => e.positionSec) ?? regular[0] ?? episodes.find(open)
}

interface GuideTileProps {
  ep: TitleEpisode
  /** The episode is on its way to the library. */
  download?: EpisodeDownload
  /** The number shown first (the guide's view: TMDB's, or the one in the anime's season). */
  no: number
  /** TMDB's own number, shown beside `no` (the released view of an anime). */
  tmdbNo?: number
  next: boolean
  canOther: boolean
  starting: boolean
  family?: FamilyMember[]
  onTap: () => void
  onSheet: () => void
}

function GuideTile({ ep, download, no, tmdbNo, next, canOther, starting, family, onTap, onSheet }: GuideTileProps) {
  const t = useT()
  const press = useLongPress(onSheet)
  const name = episodeTitle({ title: ep.name, episodeNo: no })
  const upcoming = isUpcoming(ep)
  const none = ep.sources.length === 0
  // nothing to play and nowhere to look (a kid's episode with no disk file): no sheet to open
  const inert = upcoming || (none && !canOther)
  const dur = ep.durationSec ?? 0
  const at = ep.watched ? 0 : (ep.positionSec ?? 0)
  // whole only once it is there: 99% until then
  const pct = download && download.size > 0 ? Math.min(99, Math.floor((download.done / download.size) * 100)) : 0
  let meta = dur > 0 ? humanMinutes(dur / 60) : ''
  let progress = 0
  if (upcoming) {
    const date = new Intl.DateTimeFormat(locale(), { day: 'numeric', month: 'long' }).format(new Date(`${ep.airDate}T00:00:00`))
    meta = t('episodes.upcoming', { date })
  } else if (download) {
    meta = t(download.paused ? 'episodes.paused' : 'episodes.downloading', { n: pct })
  } else if (at > 0 && dur > 0) {
    // unwatched yet: never a full bar, never «0 left» of a file longer than TMDB says
    progress = Math.min(at / dur, 0.99)
    meta = t('comp.action.remaining', { time: humanMinutes(Math.max(1, (dur - at) / 60)) })
  } else if (at > 0) {
    meta = t('episodes.progress', { time: clock(at) }) // an older server: no length to measure by
  }
  const fresh = ep.new && !ep.watched && !download
  // said of one that has aired and is nowhere: the tile only steps back
  const nowhere = none && !upcoming && !download ? t('episodes.noSources') : ''
  const faces = family?.filter((m) => !m.finished && (m.season ?? 0) === ep.season && m.episode === ep.number) ?? []
  const label = [t('comp.episode.aria', { n: no }), name !== t('comp.episode.number', { n: no }) && name, ep.watched && t('comp.card.watched'), fresh && t('episodes.new'), meta, nowhere]
    .filter(Boolean)
    .join(', ')
  return (
    <EpisodeTile
      number={no}
      eyebrow={t(ep.season === 0 ? 'comp.episode.special' : 'comp.episode.number', { n: no })}
      aside={tmdbNo === undefined ? undefined : `· ${tmdbNo}`}
      next={next}
      fresh={fresh}
      title={name}
      overview={ep.overview}
      meta={meta}
      still={ep.still}
      watched={ep.watched}
      progress={progress}
      muted={none && !download}
      note={nowhere}
      pending={download && { key: '', status: download.paused ? 'paused' : 'active', done: download.done, size: download.size }}
      busy={starting}
      family={faces}
      label={label + tileFacesLabel(faces)}
      onPlay={inert ? undefined : onTap}
      press={press}
      action={inert ? undefined : { icon: 'ellipsis', label: t('episodes.choose'), onClick: onSheet }}
    />
  )
}

export function EpisodeGuide({ kind, tmdbId, title, poster, upNext, family, stamp, onStart, starting, onPlayLibrary, onDownloadLibrary, onLoaded }: EpisodeGuideProps) {
  const { user } = useSession()
  const t = useT()
  const lang = useLang()
  const navigate = useNavigate()
  const [data, setData] = useState<TitleEpisodes | null>(null)
  const [choice, setChoice] = useState<SourceChoice | null>(null)
  // the selected season's id (animeSeasons.ts); null: the default one
  const [season, setSeason] = useState<string | null>(null)
  const [view, setView] = useState<GuideView>(() => readEpisodeView(kind, tmdbId))
  const [sheet, setSheet] = useState<TitleEpisode | null>(null)
  const loadedRef = useRef(onLoaded)
  loadedRef.current = onLoaded

  // the title the guide on screen is of, and its shown season's id
  const loadedKey = useRef('')
  const shown = useRef<string | null>(null)
  useEffect(() => {
    const ctl = new AbortController()
    const key = `${kind}-${tmdbId}`
    // the same title again: a quiet refresh that changes neither the view nor the season, and keeps what it has when it fails
    const again = loadedKey.current === key
    if (!again) {
      setData(null)
      setView(readEpisodeView(kind, tmdbId))
      setSeason(null)
    }
    Promise.all([getTitleEpisodes(kind, tmdbId, ctl.signal), getSourceChoice(kind, tmdbId, ctl.signal).catch(() => undefined)]).then(
      ([d, c]) => {
        // (a refresh that finds no guide keeps the one on screen)
        if (ctl.signal.aborted || (again && !d)) return
        loadedKey.current = key
        // what was watched must not move the reader to another season
        if (again) setSeason((s) => s ?? shown.current)
        setData(d)
        if (c !== undefined || !again) setChoice(c ?? null)
        // told in the same batch as the guide's own state, not from an effect
        // after it: the page swaps its tile rail for the guide in one commit,
        // never a frame with both
        loadedRef.current?.(d && Array.isArray(d.episodes) && d.episodes.length > 0 ? { episodes: d.episodes, choice: c ?? null } : null)
      },
      () => !ctl.signal.aborted && !again && loadedRef.current?.(null),
    )
    return () => ctl.abort()
  }, [kind, tmdbId, stamp])

  const episodes = data?.episodes ?? NO_EPISODES
  // the guide's context, stable while nothing in it changes (each addon's Host re-runs on a new one)
  const ctx = useMemo<EpisodeCtx>(() => ({ kind, tmdbId, title, poster, episodes, choice }), [kind, tmdbId, title, poster, episodes, choice])
  // the addons' players by source kind (each addon Host draws its own sheets)
  const players = useEpisodePlayers(ctx)
  const { playerFor, anyPlay, prefer, canDownload, downloadOf } = players
  const addonHosts = players.hosts
  const { start, starting: own } = useSourceStart(playerFor)
  // how the kinds sort and what they are called (the core's, and the addons' entries')
  const kinds = useSourceKinds()
  const animeSeasons = data?.animeSeasons
  const tmdb = useMemo(() => tmdbSeasons(episodes), [episodes])
  // the anime's own seasons over the episodes; null (and no «Вид» switch) when the series has none that hold an episode of the list
  const released = useMemo(() => {
    const r = animeSeasons?.length ? releasedSeasons(episodes, animeSeasons) : null
    return r && hasReleasedView(r) ? r : null
  }, [episodes, animeSeasons])
  const seasons = released && view === 'released' ? released : tmdb
  const asReleased = seasons === released
  // the Hosts stay first in the same fragment, so a guide that loads keeps their hook state
  if (!data || episodes.length === 0) return <>{addonHosts}</>

  const nextEp = nextOf(episodes, upNext)
  const seasonOf = (e: TitleEpisode | undefined) => seasons.find((g) => g.rows.some((r) => r.ep === e))?.id
  // the season of the next one; with all watched, the page's (TMDB's view) or the first
  const firstOpenSeason = seasonOf(nextEp) ?? (upNext && !asReleased ? `t${upNext.season}` : undefined)
  const wanted = season ?? firstOpenSeason ?? seasons[0]!.id
  const current = seasons.find((g) => g.id === wanted) ?? seasons[0]!
  shown.current = current.id
  // «Вид»: the place stays on the same episode in the other grouping
  const chooseView = (v: GuideView) => {
    const here = current.rows[0]?.ep
    const next = v === 'released' && released ? released : tmdb
    setView(v)
    writeEpisodeView(kind, tmdbId, v)
    setSeason(next.find((g) => g.rows.some((r) => r.ep === here))?.id ?? null)
  }
  // an anime's own seasons are «Сезон N»; what lies outside them, in TMDB's season N, says so
  const seasonName = (g: GuideSeason) => (asReleased && g.kind === 'tmdb' && g.number > 0 ? t('episodes.tmdbSeason', { n: g.number }) : seasonLabel({ number: g.number }))
  const playLibrary = (s: EpisodeSource): boolean => {
    const itemId = s.meta.itemId ?? data.title.itemId
    if (!itemId) return false
    const fileId = s.meta.fileId ?? 0
    if (onPlayLibrary) onPlayLibrary(itemId, fileId)
    else navigate(`/watch/${itemId}${fileId ? `?file=${fileId}` : ''}`)
    return true
  }
  /** Plays src; false when this build cannot. */
  const run = (ep: TitleEpisode, s: EpisodeSource): boolean => {
    if (s.kind === 'library') return playLibrary(s)
    if (!playerFor(s.kind)) return false
    // none in the chosen voice plays: the page's best stream, before a failure is shown
    void start(ep, s, false, onStart && choice ? () => onStart(ep, () => void start(ep, s, true), true) : undefined)
    return true
  }
  const byPage = (ep: TitleEpisode) => Boolean(onStart) && !choice && !ep.sources.some((s) => s.kind === 'library')
  const tap = (ep: TitleEpisode) => {
    if (onStart && byPage(ep) && ep.sources.some((s) => playerFor(s.kind))) onStart(ep, () => byGuide(ep))
    else byGuide(ep)
  }
  const byGuide = (ep: TitleEpisode) => {
    // only among what plays here: a kind with no live player never takes the tap
    const picked = pickSource(ep.sources.filter((s) => s.kind === 'library' || playerFor(s.kind)), choice, prefer, kinds.order)
    if (picked && run(ep, picked)) return
    const lib = bestSource(ep.sources.filter((s) => s.kind === 'library'))
    if (!(lib && playLibrary(lib))) setSheet(ep)
  }
  const choose = (ep: TitleEpisode, s: EpisodeSource) => {
    const remember = () => {
      const c = choiceOf(s)
      setChoice(c)
      loadedRef.current?.({ episodes, choice: c })
      putSourceChoice(kind, tmdbId, c).catch(() => undefined)
      // the newer choice by hand: the offers' row chosen before gives way
      if (user) writeTitleChoice(user.id, kind, tmdbId, null)
    }
    setSheet(null)
    if (s.kind === 'library' || !playerFor(s.kind)) {
      remember()
      run(ep, s)
      return
    }
    // one that does not play is not what every next episode should start with
    void start(ep, s, true).then((plays) => plays && remember())
  }

  const open = sheet ? (episodes.find((e) => e.season === sheet.season && e.number === sheet.number) ?? sheet) : null
  const openNo = open ? (current.rows.find((r) => r.ep === open)?.no ?? open.number) : 0
  return (
    <>
      {addonHosts}
      <EpisodeRail
        lead={
          released && (
            <SegmentedControl
              label={t('episodes.view')}
              segments={[
                { value: 'released', label: t('episodes.view.released') },
                { value: 'tmdb', label: t('episodes.view.tmdb') },
              ]}
              value={view}
              onChange={chooseView}
              row
              align="start"
            />
          )
        }
        seasons={seasons.map((g) => ({ value: g.id, label: seasonName(g) }))}
        season={current.id}
        onSeason={setSeason}
        count={current.rows.length}
      >
        {current.rows.map(({ ep: e, no, tmdbNo }) => (
          <GuideTile key={`${e.season}:${e.number}`} ep={e} download={downloadOf(e)} no={no} tmdbNo={tmdbNo} next={e === nextEp} canOther={Boolean(anyPlay)} starting={[starting, own].some((x) => x?.season === e.season && x.number === e.number)} family={family} onTap={() => tap(e)} onSheet={() => setSheet(e)} />
        ))}
      </EpisodeRail>
      {open && (
        <SourceSheet
          episode={{ number: openNo, name: open.name }}
          groups={groupSources(open.sources, lang, kinds.order)}
          // what the page would start is not known here: nothing is checked rather than the wrong row
          current={byPage(open) ? null : pickSource(open.sources, choice, prefer, kinds.order)}
          onPick={(s) => choose(open, s)}
          onOther={anyPlay ? () => (setSheet(null), anyPlay.other(open)) : undefined}
          onDownload={canDownload ? (s) => (setSheet(null), playerFor(s.kind)?.download?.(open, s)) : undefined}
          onDownloadLibrary={
            onDownloadLibrary
              ? (s) => {
                  const itemId = s.meta.itemId ?? data.title.itemId
                  if (!itemId) return
                  setSheet(null)
                  onDownloadLibrary(itemId, s.meta.fileId ?? 0)
                }
              : undefined
          }
          onClose={() => setSheet(null)}
        />
      )}
    </>
  )
}
