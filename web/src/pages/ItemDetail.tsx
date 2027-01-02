// Item page in the Apple TV style: full-bleed backdrop, logo or title,
// one line of metadata, the description, actions; for series a season switcher
// and episodes; then the cast and details. `?play=1` opens the player at once.
import { APP_NAME } from '../brand'
import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { Link, Navigate, useNavigate, useParams, useSearchParams } from 'react-router'
import { ApiError, downloadUrl, getItem, getTitle, getTrailers, imageSrcSet, imageUrl, markItemSeen, personUrl, errorText } from '../api/client'
import type { CastMember, Episode, ItemDetail as Detail, MediaFile, SourceChoice, TitleEpisode, TitleInfo, Trailer } from '../api/types'
import { MarkButton } from '../components/MarkButton'
import { ItemPanels } from '../components/ItemPanels'
import { ActionBar, episodeToPlay, type PlayOptions } from '../components/ActionBar'
import { CompressSheet } from '../components/optimize/CompressSheet'
import { actionError } from '../components/optimize/format'
import { listOptimizeJobs, revertOptimizeJob, type OptimizeJob } from '../api/optimize'
import { Notice } from '../ui/Notice'
import type { WatchWay } from '../components/WatchButton'
import { ButtonLink, Button } from '../ui/Button'
import { itemHref } from '../components/Card'
import { SubtitleSearchSheet } from '../player/SubtitleSearchSheet'
import { fromTitle } from './titleDetail'
import { TitleActionRow, useTitleWays, type TappedEpisode } from './TitleActionRow'
import { EpisodeList } from '../components/EpisodeList'
import { episodesCount } from '../components/episodes/episodeText'
import { EpisodeGuide } from '../components/episodes/EpisodeGuide'
import { FamilyProgress, TitleFamily, useFamily, useTitleFamily, type FamilyKind, type TitleKind } from '../components/FamilyProgress'
import { Icon } from '../components/Icon'
import { useTrimmedLogo } from '../components/useTrimmedImage'
import { durationSec, humanMinutes, isMultiPart, languageName, playbackParts } from '../player/timeline'
import { useEventReload } from '../state/useEventReload'
import { useSession } from '../state/session'
import { useScreenLimits } from '../state/screenTime'
import { Badges } from '../ui/Badge'
import { useLeaveDeleted } from '../components/DeleteItem'
import { RatingChips, ratingRows, useRatings } from '../components/Ratings'
import { Rail } from '../components/Rail'
import { RelatedShelves, useRelated } from '../components/RelatedShelves'
import { InlineError } from '../ui/InlineError'
import styles from './ItemDetail.module.css'
import { locale, t as tr, useT, type Key } from '../i18n'
import { LoadFailed } from '../components/LoadFailed'

/** The episode guide of a series: undefined while it loads, null when the server has none. */
type Guide = { episodes: TitleEpisode[]; choice: SourceChoice | null } | null | undefined

type State = { status: 'loading' } | { status: 'error'; message: string; notFound: boolean; forbidden?: boolean } | { status: 'ready'; item: Detail }

const KIND: Record<string, Key> = { movie: 'common.kind.movie', series: 'common.kind.series', season: 'common.kind.season', episode: 'common.kind.episode' }
const VIDEO_KINDS = new Set(['movie', 'series', 'season', 'episode'])
const FAMILY_KIND: Record<string, FamilyKind> = { movie: 'movie', episode: 'episode', series: 'series', season: 'series' }

const seasonsCount = (n: number) => tr('item.seasons', { count: n })

function quality(item: Detail): string {
  const r = item.files.map((f) => f.resolution ?? '')
  if (r.includes('4K')) return '4K'
  if (r.some((x) => x === '1080p' || x === '720p' || x === '1440p')) return 'HD'
  return ''
}

function runtimeMinutes(item: Detail): number {
  if (item.runtime) return item.runtime
  const s = playbackParts(item.files).reduce((a, f) => a + durationSec(f), 0)
  return s / 60
}

/** Text part of the metadata line: «2024 · 2 ч 46 мин» or «2019 · 2 сезона». */
function metaText(item: Detail): string[] {
  const out: string[] = []
  if (item.year) out.push(String(item.year))
  if (item.kind === 'series') {
    const regular = item.seasons.filter((s) => s.number > 0).length
    if (regular > 0) out.push(seasonsCount(regular))
    else {
      const n = item.seasons.reduce((a, s) => a + s.episodes.length, 0)
      if (n) out.push(episodesCount(n))
    }
  } else if (item.kind === 'season') {
    const n = item.seasons.reduce((a, s) => a + s.episodes.length, 0)
    if (n) out.push(episodesCount(n))
  } else {
    const m = humanMinutes(runtimeMinutes(item)) // '' under half a minute
    if (m) out.push(m)
  }
  if (item.genres.length) out.push(item.genres.slice(0, 2).join(', '))
  return out
}

/** The file whose subtitles «Найти субтитры…» looks for: a movie or an episode with one playable file. */
function subtitleFile(it: Detail): MediaFile | undefined {
  if (it.kind !== 'movie' && it.kind !== 'episode') return undefined
  return playbackParts(it.files)[0] ?? it.files[0]
}

/** Starts a browser download of an episode's file. */
const downloadEpisode = (e: Episode) => downloadItemFile(e.id, 0)

/** Starts a browser download of a file of an item (fileId 0: its first file). */
async function downloadItemFile(itemId: number, fileId: number) {
  const id = fileId || (await getItem(itemId)).files[0]?.id
  if (!id) throw new Error('no file')
  const a = document.createElement('a')
  a.href = downloadUrl(id)
  a.download = ''
  document.body.append(a)
  a.click()
  a.remove()
}

function initials(name: string) {
  return name
    .split(/\s+/)
    .filter(Boolean)
    .slice(0, 2)
    .map((w) => w.charAt(0).toLocaleUpperCase(locale()))
    .join('')
}

/** How many of the cast the page shows. */
const MAX_CAST = 30

function Person({ member }: { member: CastMember }) {
  return (
    <>
      {member.photo ? (
        <img className={styles.photo} src={imageUrl(member.photo, 240)} alt="" loading="lazy" />
      ) : (
        <span className={styles.initials} aria-hidden>
          {initials(member.name)}
        </span>
      )}
      <span className={styles.personName}>{member.name}</span>
      {member.character && <span className={styles.character}>{member.character}</span>}
    </>
  )
}

function uniqueLangs(langs: string[]): string[] {
  const out: string[] = []
  for (const l of langs.map(languageName)) if (l && !out.includes(l)) out.push(l)
  return out
}

export function ItemDetail() {
  const t = useT()
  const { id: rawId, kind: tmdbKind, tmdbId: rawTmdb } = useParams()
  const id = Number(rawId)
  // /title/:kind/:tmdbId: a TMDB title that may not be in the library (the core title page)
  const tmdbId = Number(rawTmdb)
  const isTitle = Boolean(tmdbKind && tmdbId > 0)
  const [params] = useSearchParams()
  const navigate = useNavigate()
  const { user } = useSession()
  const limits = useScreenLimits(Boolean(user?.isKid))
  const leave = useLeaveDeleted()
  const [state, setState] = useState<State>({ status: 'loading' })
  const [expanded, setExpanded] = useState(false)
  // the title of a title page (its seasons, a kid's «Попросить»; the addons' panels get it)
  const [title, setTitle] = useState<TitleInfo | undefined>(undefined)
  const [problem, setProblem] = useState('')
  const [findingSubs, setFindingSubs] = useState(false)
  // «Сжать…» (admin): the sheet, what it said, and the title's file jobs that can still be undone
  const [compressing, setCompressing] = useState(false)
  const [optimizeNote, setOptimizeNote] = useState('')
  const [undoable, setUndoable] = useState<OptimizeJob[]>([])
  const [guide, setGuide] = useState<Guide>(undefined)
  // an episode tapped in the guide, which the action row starts
  const [tapped, setTapped] = useState<TappedEpisode>()
  const [starting, setStarting] = useState(false)
  const abortRef = useRef<AbortController | null>(null)
  const autoplay = params.get('play') === '1'

  // an opened library title leaves the number on the app icon: the server is
  // told once per opening (a reload of the page does not tell again), and what
  // it answers is of no interest to the page
  const seenId = useRef(0)
  useEffect(() => {
    if (isTitle || !(id > 0) || seenId.current === id) return
    seenId.current = id
    markItemSeen(id).catch(() => {})
  }, [id, isTitle])

  // «Смотреть» on Главная: straight into the player; closing it returns there.
  useEffect(() => {
    if (autoplay && id > 0) navigate(`/watch/${id}`, { replace: true })
  }, [autoplay, id, navigate])

  const load = useCallback(
    (quiet = false) => {
      abortRef.current?.abort()
      const ac = new AbortController()
      abortRef.current = ac
      if (!quiet) setState({ status: 'loading' })
      const req: Promise<Detail | null> = isTitle
        ? getTitle(tmdbKind!, tmdbId, ac.signal).then((ti) => {
            if (ti.inLibrary && ti.libraryItemId) {
              navigate(`/item/${ti.libraryItemId}`, { replace: true })
              return null
            }
            setTitle(ti)
            return fromTitle(ti, Boolean(user?.isKid))
          })
        : getItem(id, ac.signal)
      req
        .then((item) => item && setState({ status: 'ready', item }))
        .catch((e: unknown) => {
          if (ac.signal.aborted || quiet) return
          const notFound = e instanceof ApiError && (e.status === 404 || e.status === 400)
          const forbidden = isTitle && e instanceof ApiError && e.status === 403
          setState({ status: 'error', notFound, forbidden, message: errorText(e, tr('common.loadFailed')) })
        })
    },
    [id, isTitle, tmdbKind, tmdbId, navigate, user?.isKid],
  )

  // a new title: its guide is not known yet
  useEffect(() => {
    setGuide(undefined)
    setTapped(undefined)
  }, [id, tmdbKind, tmdbId])

  useEffect(() => {
    if (autoplay) return
    setExpanded(false)
    load()
    return () => abortRef.current?.abort()
  }, [load, autoplay])

  useEventReload(() => {
    if (!autoplay) load(true)
  }, ['library.updated'])

  const item = state.status === 'ready' ? state.item : undefined
  useEffect(() => {
    if (item) document.title = `${item.title} — ${APP_NAME}`
  }, [item])

  // «Трейлер» in «Ещё»: TMDB's trailers of a library movie or series (a season's or episode's: its series')
  const [trailers, setTrailers] = useState<Trailer[]>([])
  const trailerOf = item && item.id > 0 && item.kind !== 'track' ? item.id : 0
  useEffect(() => {
    setTrailers([])
    if (!trailerOf) return
    const ac = new AbortController()
    getTrailers(trailerOf, ac.signal).then(setTrailers, () => {}) // none: no item in «Ещё»
    return () => ac.abort()
  }, [trailerOf])

  // «Вернуть оригинал»: shown while a compression of one of the title's files can be undone (the newest job of each file)
  const optimizable = Boolean(user?.isAdmin && !user.isKid) && !isTitle && item !== undefined && item.id > 0 && ['movie', 'episode', 'series', 'season'].includes(item.kind)
  const fileIds = item?.files?.map((f) => f.id).join(',') ?? ''
  const loadUndoable = useCallback(
    (signal?: AbortSignal) => {
      if (!optimizable || !fileIds) return setUndoable([])
      listOptimizeJobs({ fileIds: fileIds.split(',').map(Number) }, signal).then(
        (r) => {
          const newest = new Map<number, OptimizeJob>()
          for (const j of r.jobs ?? []) if (!newest.has(j.fileId)) newest.set(j.fileId, j) // newest first
          setUndoable([...newest.values()].filter((j) => j.canRevert))
        },
        () => setUndoable([]),
      )
    },
    [optimizable, fileIds],
  )
  useEffect(() => {
    const ac = new AbortController()
    loadUndoable(ac.signal)
    return () => ac.abort()
  }, [loadUndoable])
  const revertCompression = async () => {
    try {
      for (const j of undoable) await revertOptimizeJob(j.id)
      setOptimizeNote('')
      load(true)
    } catch (e) {
      setOptimizeNote(actionError(e, t))
    }
    loadUndoable()
  }

  const logoSrc = imageUrl(item?.logo)
  const [logoFailed, setLogoFailed] = useState(false)
  useEffect(() => setLogoFailed(false), [logoSrc])
  const { url: trimmedLogo, dark: darkLogo } = useTrimmedLogo(logoSrc && !logoFailed ? logoSrc : undefined)
  // IMDb and Rotten Tomatoes: after the page, never holding it up
  const ratings = useRatings(item && (item.kind === 'movie' || item.kind === 'series') ? item.imdbId : undefined)
  // «Семья»: where the other profiles are (the server lists nobody for a kid)
  const family = useFamily(item && VIDEO_KINDS.has(item.kind) ? item.id : 0, !isTitle && !user?.isKid)
  // the same for a title outside the library: where they stopped in an addon's copy of it
  const titleKind: TitleKind | undefined = tmdbKind === 'movie' || tmdbKind === 'series' ? tmdbKind : undefined
  const titleFamily = useTitleFamily(titleKind ?? 'movie', tmdbId, isTitle && titleKind !== undefined && !user?.isKid)
  // «Коллекция» and «Похожие»: library movies and series, after the page
  const related = useRelated(item?.id ?? 0, !isTitle && (item?.kind === 'movie' || item?.kind === 'series'), item)

  if (autoplay) return <div className={styles.blank} />
  if (state.status === 'loading') return <DetailSkeleton />
  if (state.status === 'error') {
    // a kid's title page above its age limit: «Недоступно для этого профиля», nothing of the title
    if (state.forbidden)
      return (
        <LoadFailed
          as="h1"
          inset
          icon="lock"
          title={state.message}
          actions={
            <ButtonLink to="/" variant="secondary">
              {t('item.toHome')}
            </ButtonLink>
          }
        />
      )
    return (
      <LoadFailed
        as="h1"
        inset
        icon={state.notFound ? 'info' : 'cloud'}
        title={state.notFound ? t('item.notFound') : t('common.loadFailed')}
        message={state.notFound && !isTitle ? t('item.notFoundText') : state.message}
        retry={t('common.retry')}
        onRetry={() => load()}
        actions={
          state.notFound ? (
            <ButtonLink to="/" variant="secondary">
              {t('item.toHome')}
            </ButtonLink>
          ) : undefined
        }
      />
    )
  }

  const it = state.item
  // music and books (an old /item link from Files or Stats): their own page
  if (!VIDEO_KINDS.has(it.kind)) return <Navigate to={it.kind === 'track' ? '/music' : itemHref(it.kind, it.id)} replace />
  const backdropRef = it.backdrop || it.poster
  const backdrop = imageUrl(backdropRef, 1280)
  const isShow = it.kind === 'series' || it.kind === 'season'
  const next = isShow ? episodeToPlay(it) : undefined
  const meta = metaText(it)
  const q = quality(it)
  const multiPart = isMultiPart(it.files)
  // a series with a TMDB id: the episode guide (every source of every
  // episode) where the episode tiles were; the tiles stay when it has none
  const guideTmdb = it.kind === 'series' ? (isTitle ? tmdbId : (it.tmdbId ?? 0)) : 0
  // the tile rail stays until the guide has episodes (its load can be an on-demand refresh of seconds)
  const showTiles = isShow && it.seasons.length > 0 && (guideTmdb === 0 || !guide)
  const subsFile = user?.isAdmin && !isTitle ? subtitleFile(it) : undefined
  // «Удалить»: admins, items on the server (a TMDB title has no files here)
  const canDelete = Boolean(user?.isAdmin && !user.isKid) && !isTitle && it.id > 0

  const play = (opts: PlayOptions = {}) => {
    const qs = new URLSearchParams()
    if (opts.fromStart) qs.set('t', '0')
    if (opts.fileId) qs.set('file', String(opts.fileId))
    const target = isShow && next ? next.id : it.id
    // «Смотреть» here already was the choice between the Family's place and the own mark
    navigate(`/watch/${target}${qs.size ? `?${qs}` : ''}`, { state: { ownChosen: true } })
  }

  const audioLangs = uniqueLangs(it.files.flatMap((f) => f.audio.map((a) => a.lang)))
  const subLangs = uniqueLangs(it.files.flatMap((f) => f.subs.filter((s) => !s.burnIn).map((s) => s.lang)))
  const info: [string, string][] = [
    [t('item.info.genre'), it.genres.join(', ')],
    [t('item.info.originalTitle'), it.originalTitle && it.originalTitle !== it.title ? it.originalTitle : ''],
    [t('item.info.year'), it.year ? String(it.year) : ''],
    [t('item.info.runtime'), !isShow && runtimeMinutes(it) > 0 ? humanMinutes(runtimeMinutes(it)) : ''],
    [t('item.info.rating'), it.rating ?? ''],
    ...ratingRows(t, ratings),
    [t('common.quality'), [...new Set(it.files.map((f) => f.resolution).filter(Boolean))].join(', ')],
    [t('item.info.audio'), audioLangs.join(', ')],
    [t('common.subtitles'), subLangs.join(', ')],
    [t('common.kind.file'), multiPart ? t('item.info.parts', { count: it.files.length }) : ''],
  ]
  const shownInfo = info.filter(([, v]) => v)

  // «Смотреть» plays the server's file; the addons' watch ways join its ▾
  // the mark is the one «Хочу посмотреть» of a library movie or series (it keeps the watchlist in step)
  const marked = (it.kind === 'series' || it.kind === 'movie') && it.id > 0 && Boolean(it.tmdbId)
  const actionBar = (moreWays?: WatchWay[], waysMenu?: boolean) => (
    <ActionBar
      item={it}
      watchlistButton={!marked}
      onPlay={play}
      moreWays={moreWays}
      waysMenu={waysMenu}
      onChanged={() => load(true)}
      onFindSubtitles={subsFile ? () => setFindingSubs(true) : undefined}
      onCompress={optimizable ? () => (setOptimizeNote(''), setCompressing(true)) : undefined}
      onRevertCompression={undoable.length > 0 ? () => void revertCompression() : undefined}
      trailers={trailers}
      deletion={
        canDelete
          ? {
              itemId: it.id,
              title: it.title,
              onDeleted: (d) => {
                if (!d.whole) load(true) // one season went: the series stays
                else leave(it.kind === 'movie' ? '/movies' : it.seriesId ? `/item/${it.seriesId}` : '/series')
              },
            }
          : undefined
      }
      toggles={
        // «Отметка»: the profile's state on the title (tracking)
        marked ? <MarkButton key={`${it.kind}-${it.tmdbId}`} kind={it.kind === 'movie' ? 'movie' : 'series'} tmdbId={it.tmdbId!} /> : null
      }
    />
  )

  return (
    <article className={styles.page} aria-labelledby="item-title">
      <div className={[styles.hero, isShow ? styles.heroShow : ''].join(' ')}>
        <div className={styles.backdrop} aria-hidden>
          {backdrop && <img src={backdrop} srcSet={imageSrcSet(backdropRef, 640, 1920)} sizes="100vw" alt="" fetchPriority="high" decoding="async" draggable={false} />}
        </div>
        <div className={styles.scrim} aria-hidden />
        <div className={styles.copy}>
          {it.kind === 'episode' && it.seriesId ? (
            <Link to={`/item/${it.seriesId}`} className={styles.eyebrowLink}>
              {it.subtitle}
              <Icon name="chevronRight" size={14} strokeWidth={2.6} />
            </Link>
          ) : (
            KIND[it.kind] && <p className={styles.eyebrow}>{t(KIND[it.kind]!)}</p>
          )}
          {logoSrc && !logoFailed ? (
            <h1 id="item-title" className={styles.logoTitle}>
              <img
                src={trimmedLogo ?? logoSrc}
                data-ready={trimmedLogo ? true : undefined}
                data-dark={darkLogo || undefined}
                alt={it.title}
                className={styles.logo}
                onError={() => setLogoFailed(true)}
              />
            </h1>
          ) : (
            <h1 id="item-title" className={styles.title}>
              {it.title}
            </h1>
          )}
          <p className={styles.meta}>
            {meta.map((m, i) => (
              <span key={m}>
                {i > 0 && <span className={styles.sep}>·</span>}
                {m}
              </span>
            ))}
            {it.rating && <span className={styles.badge}>{it.rating}</span>}
            {q && <span className={styles.badge}>{q}</span>}
            <RatingChips ratings={ratings} className={styles.badge} />
          </p>
          <Badges items={it.badges} className={styles.badges} />
          {it.overview && (
            <div className={styles.overviewWrap}>
              <p className={[styles.overview, expanded ? styles.expanded : ''].join(' ')}>{it.overview}</p>
              {!expanded && it.overview.length > 200 && (
                <Button variant="link" className={styles.more} onClick={() => setExpanded(true)}>
                  {t('item.readMore')}
                </Button>
              )}
            </div>
          )}
          {isTitle ? (
            <>
              <TitleActionRow item={it} tmdbId={tmdbId} kidRequest={title?.kidRequest} guide={guide} tapped={tapped} onStarting={setStarting} />
              {titleKind && <TitleFamily kind={titleKind} tmdbId={tmdbId} members={titleFamily} />}
              <ItemPanels item={it} title={title} />
            </>
          ) : (
            <>
              <LibraryActions item={it} render={actionBar} />
              <FamilyProgress
                members={family}
                kind={FAMILY_KIND[it.kind] ?? 'movie'}
                onOpen={(m) => navigate(`/watch/${m.itemId}?t=${m.next ? 0 : Math.floor(m.positionMs / 1000)}`)}
              />
              {optimizeNote && <Notice tone="accent">{optimizeNote}</Notice>}
              {compressing && (
                <CompressSheet
                  scope={it.files.length > 0 ? { fileIds: it.files.map((f) => f.id) } : { itemIds: [it.id] }}
                  kinds={['video']}
                  title={it.title}
                  onClose={() => setCompressing(false)}
                  onQueued={(n) => setOptimizeNote(t(n > 0 ? 'optimize.queued' : 'optimize.queued.none', { count: n }))}
                />
              )}
              {findingSubs && subsFile && (
                <SubtitleSearchSheet fileId={subsFile.id} onClose={() => setFindingSubs(false)} onDownloaded={() => load(true)} />
              )}
              <ItemPanels item={it} />
            </>
          )}
        </div>
      </div>

      <div className={styles.sections}>
        {problem && (
          <InlineError className={styles.acquireError}>{problem}</InlineError>
        )}
        {guideTmdb > 0 && (
          <EpisodeGuide key={`${it.kind}-${guideTmdb}`} kind="series" tmdbId={guideTmdb} title={it.title} poster={it.poster} upNext={next && { season: next.seasonNo, number: next.episodeNo }} family={isTitle ? titleFamily : family} stamp={it} onLoaded={setGuide}
            onStart={isTitle && !user?.isKid ? (episode, byGuide, past) => setTapped((was) => ({ episode, byGuide, past, n: (was?.n ?? 0) + 1 })) : undefined}
            starting={starting ? tapped?.episode : undefined}
            // a kid whose video is limited does not download («Экранное время»)
            onDownloadLibrary={
              limits.video
                ? undefined
                : (itemId, fileId) => {
                    setProblem('')
                    downloadItemFile(itemId, fileId).catch(() => setProblem(t('item.downloadEpisodeFailed')))
                  }
            }
          />
        )}
        {showTiles && (
          <EpisodeList
            key={it.id}
            seasons={it.seasons}
            initialSeason={next?.seasonNo}
            nextId={next?.progress && next.progress > 0 ? next.id : it.next?.id}
            seriesArt={{ poster: it.poster, backdrop: it.backdrop }}
            family={family}
            onPlay={(e) => navigate(`/watch/${e.id}`)}
            // a kid whose video is limited does not download («Экранное время»)
            onDownload={
              limits.video
                ? undefined
                : (e) => {
                    setProblem('')
                    downloadEpisode(e).catch(() => setProblem(t('item.downloadEpisodeFailed')))
                  }
            }
          />
        )}

        {it.cast.length > 0 && (
          <section className={styles.cast} aria-labelledby="cast-title">
            <h2 id="cast-title" className={styles.sectionTitle}>
              {t('item.cast')}
            </h2>
            <Rail labelledBy="cast-title" listClassName={styles.castRow}>
              {it.cast.slice(0, MAX_CAST).map((c) => (
                <li key={`${c.id ?? ''}-${c.name}-${c.character ?? ''}`} className={styles.person}>
                  {/* the person's own page (IMDb, else TMDB) in a new tab; the server refuses a kid */}
                  {c.id && !user?.isKid ? (
                    <a className={styles.personLink} href={personUrl(c.id)} target="_blank" rel="noopener noreferrer">
                      <Person member={c} />
                    </a>
                  ) : (
                    <Person member={c} />
                  )}
                </li>
              ))}
            </Rail>
          </section>
        )}

        <RelatedShelves itemId={it.id} rows={related} />

        {shownInfo.length > 0 && (
          <section className={styles.info} aria-labelledby="info-title">
            <h2 id="info-title" className={styles.sectionTitle}>
              {t('item.info.title')}
            </h2>
            <dl className={styles.infoGrid}>
              {shownInfo.map(([k, v]) => (
                <div key={k}>
                  <dt>{k}</dt>
                  <dd>{v}</dd>
                </div>
              ))}
            </dl>
          </section>
        )}
      </div>
    </article>
  )
}

/**
 * A library item's action row: its «Смотреть ▾» gets «С сервера», then the
 * addons' watch ways, the title page's one way list (useTitleWays: ids,
 * `useAvailable`, `?way=`).
 */
function LibraryActions({ item, render }: { item: Detail; render: (more: WatchWay[], menu: boolean) => ReactNode }) {
  const list = useTitleWays(item, 1)
  return (
    <>
      {render(list.ways, list.menu)}
      {list.node}
    </>
  )
}

function DetailSkeleton() {
  const t = useT()
  return (
    <div className={styles.page} aria-busy="true" aria-label={t('common.loading')}>
      <div className={styles.hero}>
        <div className={styles.skeletonBackdrop} />
        <div className={styles.copy}>
          <div className={styles.skeletonTitle} />
          <div className={styles.skeletonLine} />
          <div className={`${styles.skeletonLine} ${styles.w60}`} />
        </div>
      </div>
    </div>
  )
}
