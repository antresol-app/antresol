// /watch/:id — resolves what to play (a movie, an episode, or the next
// episode of a series/season), where to start, and what comes next, then
// hands over to VideoPlayer. Closing returns to wherever the viewer came from.
import { Button } from '../ui/Button'
import { Spinner } from '../ui/Spinner'
import { APP_NAME } from '../brand'
import { useCallback, useEffect, useState, useLayoutEffect } from 'react'
import { useLocation, useNavigate, useParams, useSearchParams } from 'react-router'
import { ApiError, getItem, getProgress, getTrackPrefs, joinTogether, restoreOwnMark, errorText } from '../api/client'
import type { Episode, ItemDetail, ItemProgress, TogetherJoin, TrackPrefs } from '../api/types'
import type { TrackActionItem } from '../addons/registry'
import { episodeToPlay, ownPlace } from '../components/ActionBar'
import { episodeCode, episodeTitle } from '../components/episodes/episodeText'
import { Icon } from '../components/Icon'
import { clock, durationSec, playbackParts, resumeSec } from '../player/timeline'
import { VideoPlayer, type UpNext } from '../player/VideoPlayer'
import { asTrackPrefs } from '../player/trackPrefs'
import { rememberSettled } from '../player/rememberQueue'
import { togetherLine } from '../together/itemLine'
import { expectedPosition } from '../together/sync'
import styles from './Player.module.css'
import { audio } from '../player/audio/engine'
import { useT } from '../i18n'

/**
 * A member of a «Семья» whose place in the item is the Family's, with an own
 * mark to go back to: asked before the video starts. `target` is the item the
 * mark is of (the episode, or its series).
 */
interface OwnChoice {
  target: number
  progress: ItemProgress
}

type State =
  | { status: 'loading' }
  | { status: 'error'; message: string }
  | { status: 'ready'; item: ItemDetail; series?: ItemDetail; tracks?: TrackPrefs; choice?: OwnChoice; together?: JoinedSession; togetherNotice?: string }

/**
 * A session the page came into («Смотреть вместе», `?together=<id>`): the join's answer, and where the shared place
 * is now (seconds in the title; the server's snapshot moved on by the time since it was taken), for the player to
 * start at, not at the start and not at the place the invitation was made from.
 */
interface JoinedSession {
  join: TogetherJoin
  /** Wall clock (ms) when the join's answer came in: the server's clock in it is of that moment. */
  joinedAt: number
  startSec: number
}

/** Passed on with a navigation once the choice is made (or never to be asked): the player does not ask again. */
const chosen = (state: unknown) => ({ ...(typeof state === 'object' && state !== null ? state : {}), ownChosen: true })

/** The Family's place with an own mark to choose from, for the movie or episode about to play; none for a plain profile. */
async function ownChoice(item: ItemDetail, series: ItemDetail | undefined, signal: AbortSignal): Promise<OwnChoice | undefined> {
  const ask = (target: number) => getProgress(target, signal).then((progress) => ({ target, progress }), () => undefined)
  const own = await ask(item.id)
  if (own?.progress.own && own.progress.viaFamily) return own
  // an episode that is where its series resumes: the series' own mark is the one to go back to
  if (item.kind === 'episode' && item.seriesId && series?.next?.id === item.id) {
    const s = await ask(item.seriesId)
    if (s?.progress.own && s.progress.viaFamily) return s
  }
  return undefined
}

/** Episode after `id`: strictly the next one in order (seasons by number, specials last). The series' «next» (where it
 * resumes) is not looked at: an episode with progress further on is no reason to skip the ones in between. */
export function nextEpisode(series: ItemDetail, id: number): Episode | undefined {
  const order = [...series.seasons]
    .sort((a, b) => (a.number === 0 ? 1 : b.number === 0 ? -1 : a.number - b.number))
    .flatMap((s) => [...s.episodes].sort((a, b) => a.episodeNo - b.episodeNo))
  const i = order.findIndex((e) => e.id === id)
  if (i < 0) return undefined
  return order[i + 1]
}

export function Player() {
  const t = useT()
  // Video and music never play over each other: the music pauses and hands
  // the system media controls (keys, lock screen) to the video. A layout
  // effect runs before the VideoPlayer's own (passive) Media Session effect.
  useLayoutEffect(() => audio.yieldSession(), [])
  const { id: raw } = useParams()
  const id = Number(raw)
  const [params] = useSearchParams()
  // «Смотреть вместе»: the session this page is for (0: none)
  const togetherId = Number(params.get('together')) || 0
  // a session opened (id) or left (0) from the player on this address: it rules the next episode's address
  const [own, setOwn] = useState<{ key: string; id: number } | null>(null)
  const navigate = useNavigate()
  const location = useLocation()
  const [state, setState] = useState<State>({ status: 'loading' })
  // the choice between the Family's place and the own mark was made (or is not asked)
  const [decided, setDecided] = useState(false)
  const [restoring, setRestoring] = useState(false)

  useEffect(() => {
    const ac = new AbortController()
    setState({ status: 'loading' })
    setDecided(false)
    ;(async () => {
      const item = await getItem(id, ac.signal)
      // A series or season plays its next episode.
      if (item.kind === 'series' || item.kind === 'season') {
        const ep = episodeToPlay(item)
        if (!ep) throw new ApiError(404, t('player.page.noEpisodes'))
        navigate(`/watch/${ep.id}${location.search}`, { replace: true, state: location.state })
        return
      }
      // the profile's track defaults, its choices in the series and the
      // subtitle offsets; without them (an older server) the player still plays
      // after the choices still being sent (one made just before «Следующая серия»)
      const tracksReq = rememberSettled()
        .then(() => getTrackPrefs(item.id, ac.signal))
        .then(asTrackPrefs, () => undefined)
      let series: ItemDetail | undefined
      if (item.kind === 'episode' && item.seriesId) {
        series = await getItem(item.seriesId, ac.signal).catch(() => undefined)
      }
      if (item.files.length === 0) throw new ApiError(404, t('player.page.fileMissing'))
      const tracks = await tracksReq
      // opened without a position of its own (not «С начала» or a jump to a place) and not from
      // a page that already offered the choice: «Откуда продолжить?»
      const asks = new URLSearchParams(location.search).get('t') === null && !(location.state as { ownChosen?: boolean } | null)?.ownChosen && (item.kind === 'movie' || item.kind === 'episode') && togetherId === 0
      const choice = asks ? await ownChoice(item, series, ac.signal) : undefined
      // Last, so the voice token is fresh and nothing sits between joining and the player: the session says where
      // it is (and, when it has moved on to another title since the invitation, which one is on)
      let together: JoinedSession | undefined
      let togetherNotice: string | undefined
      if (togetherId > 0) {
        try {
          const join = await joinTogether(togetherId, ac.signal)
          const joinedAt = Date.now()
          const on = join.session.state.itemId || join.session.item.id
          if (on !== item.id) {
            navigate(`/watch/${on}${location.search}`, { replace: true, state: location.state })
            return
          }
          // a session nobody has put a place in yet (seq 0) starts where this profile would
          together = { join, joinedAt, startSec: join.session.state.seq > 0 ? expectedPosition(join.session.state, join.session.serverMs) : -1 }
        } catch (e) {
          if (ac.signal.aborted) return
          // an invitation that expired, a full session, a title this profile may not watch: the title is still this
          // profile's to play (or its own player says it cannot), alone, and the next episode is not in the session
          togetherNotice = errorText(e, t('wt.joinFailed'))
          setOwn({ key: location.key, id: 0 })
        }
      }
      if (ac.signal.aborted) return
      setState({ status: 'ready', item, series, tracks, choice, together, togetherNotice })
    })().catch((e: unknown) => {
      if (ac.signal.aborted) return
      setState({ status: 'error', message: errorText(e, t('player.page.openFailedDot')) })
    })
    return () => ac.abort()
  }, [id, navigate, location.search, location.state, togetherId])

  const close = useCallback(() => {
    // Opened from inside the app: go back. Opened by a link: go to the item page.
    if (location.key !== 'default' && window.history.length > 1) navigate(-1)
    else navigate(`/item/${id}`, { replace: true })
  }, [id, location.key, navigate])

  useEffect(() => {
    if (state.status === 'ready') document.title = `${state.item.title} — ${APP_NAME}`
  }, [state])

  if (state.status === 'loading') {
    return (
      <div className={styles.screen} aria-busy="true" aria-label={t('common.loading')}>
        <Spinner track className={styles.spinner} />
      </div>
    )
  }
  if (state.status === 'error') {
    return (
      <div className={styles.screen} role="alert">
        <Icon name="warning" size={40} strokeWidth={1.6} />
        <h1>{t('player.page.openFailed')}</h1>
        <p>{state.message}</p>
        <Button className={styles.button} onClick={close}>
          {t('common.close')}
        </Button>
      </div>
    )
  }

  const { item, series, tracks, choice, together, togetherNotice } = state
  const fileParam = Number(params.get('file')) || undefined
  const parts = playbackParts(item.files, fileParam)
  const total = parts.reduce((a, f) => a + durationSec(f), 0)
  const tParam = params.get('t')
  const start = together && together.startSec >= 0 ? together.startSec : tParam !== null ? Math.max(0, Number(tParam) || 0) : resumeSec(item.progress, total)

  const isEpisode = item.kind === 'episode'
  const ep = isEpisode ? series?.seasons.flatMap((s) => s.episodes).find((e) => e.id === item.id) : undefined

  if (choice && !decided) {
    const own = choice.progress.own!
    const family = choice.progress.viaFamily!.name
    const label = ep ? t('comp.action.watchEpisode', { code: episodeCode(ep) }) : t('comp.action.watch')
    // the own mark: its item (the episode it is of), from its place; a finished one starts the next
    const goOwn = async () => {
      setRestoring(true)
      try {
        await restoreOwnMark(choice.target)
        const next = { replace: true, state: chosen(location.state) }
        if (!own.played) navigate(`/watch/${own.itemId}?t=${Math.floor(own.positionMs / 1000)}`, next)
        else navigate(isEpisode && item.seriesId ? `/watch/${item.seriesId}` : `/watch/${item.id}?t=0`, next)
      } catch (e) {
        setRestoring(false)
        setState({ status: 'error', message: errorText(e, t('player.page.openFailedDot')) })
      }
    }
    return (
      <div className={styles.screen}>
        <h1>{t('player.ownChoice.title')}</h1>
        <Button className={styles.button} size="large" icon="play" onClick={() => setDecided(true)}>
          {start > 0 ? t('comp.action.resumeFromFamily', { time: clock(start), family }) : t('comp.action.withFamily', { label, family })}
        </Button>
        <Button variant="secondary" size="large" loading={restoring} onClick={() => void goOwn()}>
          {t('player.ownChoice.own', { place: ownPlace(own) })}
        </Button>
        <Button variant="plain" onClick={close}>
          {t('common.close')}
        </Button>
      </div>
    )
  }
  const title = isEpisode ? (series?.title ?? item.subtitle.split(' · ')[0] ?? item.title) : item.title
  const subtitle = isEpisode && ep ? `${episodeCode(ep)} · ${episodeTitle(ep)}` : isEpisode ? item.subtitle : item.year ? String(item.year) : undefined

  const n = isEpisode && series ? nextEpisode(series, item.id) : undefined
  // in a session the next episode is the session's: its id stays on the address (a session left is dropped)
  const sessionId = own && own.key === location.key ? own.id : togetherId
  const sessionQs = sessionId > 0 ? `?together=${sessionId}` : ''
  const next: UpNext | undefined = n
    ? {
        id: n.id,
        code: episodeCode(n),
        title: episodeTitle(n),
        image: n.backdrop || n.poster,
        play: () => navigate(`/watch/${n.id}${sessionQs}`, { replace: true, state: chosen(location.state) }),
      }
    : undefined

  const trackActionItem: TrackActionItem | undefined = isEpisode
    ? item.seriesId
      ? { id: item.seriesId, title, kind: 'series' }
      : undefined
    : item.kind === 'movie'
      ? { id: item.id, title, kind: 'movie' }
      : undefined
  return (
    <VideoPlayer
      key={`${item.id}-${parts.map((p) => p.id).join(',')}`}
      itemId={item.id}
      title={title}
      subtitle={subtitle}
      artwork={item.poster || item.backdrop}
      parts={parts}
      startSec={start}
      next={next}
      onClose={close}
      tracks={tracks}
      // the addons' track actions are of the movie, or of the series of an episode
      trackActionItem={trackActionItem}
      // «Продолжить на TV»: this movie or episode, from where it is now
      sendTo={{ item: { id: item.id } }}
      // «Смотреть вместе»: this movie or episode, in the session the address names (if it does)
      together={{ line: togetherLine(item, ep, series?.title), notice: togetherNotice, join: together?.join, joinedAt: together?.joinedAt, onSession: (sid) => setOwn({ key: location.key, id: sid }), goToItem: (to) => navigate(`/watch/${to}${sessionQs}`, { replace: true, state: chosen(location.state) }) }}
    />
  )
}
