// «Поиск»: one centred column — the title, one field and one filter (Всё,
// Фильмы, Сериалы, Музыка, Книги, Аудиокниги, Манга) centred in it. The
// library answers at once: the top row puts «Лучшее совпадение» (a compact
// card with one action: «Слушать», «Смотреть» or «Открыть») beside the first
// five songs (or «Ещё совпадения»), then a rail per
// kind, kinds with a few results sharing a row. A kid gets «Найти и
// попросить» (RequestSearch, core) while requests are open; anyone else gets
// the addons' search blocks (searchBlocks; an `adds: false` one only while
// none adds, useSearchBlocks) under the results, for a query of two letters
// or more. The query and the filter live in the URL (?q=, ?scope=).
import { Artwork } from '../ui/Artwork'
import { TextField } from '../ui/TextField'
import { APP_NAME } from '../brand'
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router'
import { getAlbum, getArtist, getHome, imageUrl, search, errorText } from '../api/client'
import { SEARCH_SCOPES, type SearchScope } from '../app/sections'
import type { Card, Home as HomeData, SearchResult, Song } from '../api/types'
import { Button, ButtonLink } from '../ui/Button'
import { Card as Surface } from '../ui/Card'
import { Card as MediaCard, cardHref, isBookKind, isSquareKind } from '../components/Card'
import { Icon, type IconName } from '../components/Icon'
import { SegmentedControl, type Segment } from '../ui/SegmentedControl'
import { Shelf } from '../components/Shelf'
import { audio } from '../player/audio/engine'
import { songItems } from '../player/audio/queue'
import { useSession } from '../state/session'
import { answerSlot, lastAnswer, rememberAnswer } from '../state/lastAnswer'
import { useLibraryScope } from '../state/libraryScope'
import { AddonBoundary, useCanAddState, useSearchBlocks } from '../addons/slots'
import { RequestSearch } from './RequestSearch'
import { TrackList } from './music/TrackList'
import { t as tr, useT, type Key } from '../i18n'
import { KIND_ICON, kindLabel, useDebounced, type Found } from '../state/searchKinds'
import { EmptyState } from '../ui/EmptyState'
import { Skeleton } from '../ui/Skeleton'
import styles from './Search.module.css'

// (re-exported for the pages that import them from here)
export { KIND_ICON, kindLabel, useDebounced, type Found } from '../state/searchKinds'

/** Card sections of «В медиатеке», in page order (songs sit between albums and books). */
const SECTIONS: { key: Exclude<keyof SearchResult, 'songs'>; title: Key }[] = [
  { key: 'library', title: 'search.section.library' },
  { key: 'artists', title: 'common.artists' },
  { key: 'albums', title: 'common.albums' },
  { key: 'books', title: 'common.books' },
  { key: 'audiobooks', title: 'common.audiobooks' },
  { key: 'comics', title: 'common.mangaComics' },
]

const fold = (s: string) => s.toLowerCase().replaceAll('ё', 'е').trim()

/** «Лучшее совпадение»: the first card (sections in page order, songs aside) whose title is the query. */
export function bestMatch(r: SearchResult, q: string): Card | undefined {
  const want = fold(q)
  if (!want) return undefined
  for (const s of SECTIONS) {
    const hit = (r[s.key] ?? []).find((c) => fold(c.title) === want)
    if (hit) return hit
  }
  return undefined
}

const normalized = (r: Partial<SearchResult>): SearchResult => ({
  library: r.library ?? [],
  artists: r.artists ?? [],
  albums: r.albums ?? [],
  songs: r.songs ?? [],
  books: r.books ?? [],
  audiobooks: r.audiobooks ?? [],
  comics: r.comics ?? [],
})
const isEmpty = (r: SearchResult) => r.songs.length === 0 && SECTIONS.every((s) => r[s.key].length === 0)

/** The page's one filter: it narrows the library's answer and picks the catalog of «Найти и добавить». */
const scopeSegments = (): Segment<SearchScope>[] => [
  { value: 'all', label: tr('search.scope.all') },
  { value: 'movies', label: tr('common.movies') },
  { value: 'series', label: tr('common.series') },
  { value: 'music', label: tr('common.music') },
  { value: 'books', label: tr('common.books') },
  { value: 'audiobooks', label: tr('common.audiobooks'), short: tr('search.scope.audiobooksShort') },
  { value: 'comics', label: tr('common.kind.manga') },
]
const scopeParam = (v: string | null): SearchScope => SEARCH_SCOPES.find((s) => s === v) ?? 'all'

/** Narrow a library answer to a scope (each kind of book is a scope of its own). */
export function inScope(r: SearchResult, scope: SearchScope): SearchResult {
  const none = normalized({})
  switch (scope) {
    case 'movies':
      return { ...none, library: r.library.filter((c) => c.kind === 'movie') }
    case 'series':
      return { ...none, library: r.library.filter((c) => c.kind === 'series') }
    case 'music':
      return { ...none, artists: r.artists, albums: r.albums, songs: r.songs }
    case 'books':
      return { ...none, books: r.books }
    case 'audiobooks':
      return { ...none, audiobooks: r.audiobooks }
    case 'comics':
      return { ...none, comics: r.comics }
    default:
      return r
  }
}

/** «Лучшее совпадение», else the first card of the first non-empty section. */
export function topResult(r: SearchResult, q: string): Card | undefined {
  return bestMatch(r, q) ?? SECTIONS.map((s) => r[s.key][0]).find(Boolean)
}

const RECENT_KEY = 'vault.recentSearches'
function loadRecent(): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(RECENT_KEY) ?? '[]')
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string').slice(0, 8) : []
  } catch {
    return []
  }
}
function saveRecent(list: string[]) {
  try {
    localStorage.setItem(RECENT_KEY, JSON.stringify(list))
  } catch {
    /* private mode: recent searches just do not persist */
  }
}

interface Tile {
  key: string
  title: Key
  scope: SearchScope
  grad: string
  icon: IconName
  kinds: string[]
}
const TILES: Tile[] = [
  { key: 'movies', title: 'common.movies', scope: 'movies', grad: 'var(--tile-movies)', icon: 'film', kinds: ['movie'] },
  { key: 'series', title: 'common.series', scope: 'series', grad: 'var(--tile-series)', icon: 'tv', kinds: ['series'] },
  { key: 'music', title: 'common.music', scope: 'music', grad: 'var(--tile-music)', icon: 'music', kinds: ['album', 'artist'] },
  { key: 'books', title: 'common.books', scope: 'books', grad: 'var(--tile-books)', icon: 'book', kinds: ['book'] },
  { key: 'audiobooks', title: 'common.audiobooks', scope: 'audiobooks', grad: 'var(--tile-audiobooks)', icon: 'headphones', kinds: ['audiobook'] },
  { key: 'comics', title: 'common.mangaComics', scope: 'comics', grad: 'var(--tile-comics)', icon: 'book', kinds: ['comic'] },
]

/** The first poster of each kind the home screen shows. */
function tileArt(h: HomeData): Record<string, string> {
  const out: Record<string, string> = {}
  for (const c of [...(h.hero ?? []), ...(h.shelves ?? []).flatMap((s) => s.cards ?? [])]) {
    const p = c.poster || c.backdrop
    for (const tile of TILES) if (!out[tile.key] && p && tile.kinds.includes(c.kind)) out[tile.key] = p
  }
  return out
}

const TILE_ART = 'search tiles'

/** Artwork for the browse tiles, from Главная's kept answer when there is one; kept for the next visit (state/lastAnswer). */
function useTileArt(): Record<string, string> {
  const { scope } = useLibraryScope()
  const [art, setArt] = useState<Record<string, string>>(() => {
    const kept = lastAnswer<Record<string, string>>(TILE_ART)
    if (kept) return kept
    const home = lastAnswer<HomeData>(`home ${scope}`)
    return home ? tileArt(home) : {}
  })
  const have = useRef(Object.keys(art).length > 0).current
  useEffect(() => {
    if (have) return
    const ac = new AbortController()
    const slot = answerSlot(TILE_ART)
    getHome(ac.signal).then(
      (h) => {
        const out = tileArt(h)
        rememberAnswer(slot, out)
        setArt(out)
      },
      () => {},
    )
    return () => ac.abort()
  }, [have])
  return art
}

export function Search() {
  const t = useT()
  const { user } = useSession()
  // the addons' blocks (never a kid's); a kid, while requests are open
  // (canRequest), gets the core's «Найти и попросить» (RequestSearch)
  const kid = Boolean(user?.isKid)
  const asks = kid && Boolean(user?.canRequest)
  const blocks = useSearchBlocks()
  // undefined while the addons load: the hint waits rather than flip
  const addKnown = useCanAddState()
  const canAdd = addKnown === true
  const [params, setParams] = useSearchParams()
  const [text, setText] = useState(params.get('q') ?? '')
  const scope = scopeParam(params.get('scope'))
  const [recent, setRecent] = useState(loadRecent)
  const art = useTileArt()
  const q = useDebounced(text.trim(), 250)
  const [library, setLibrary] = useState<Found<SearchResult>>({ status: 'idle' })
  const inputRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    document.title = t('search.documentTitle', { app: APP_NAME })
    inputRef.current?.focus()
  }, [])

  useEffect(() => {
    setParams(
      (p) => {
        const n = new URLSearchParams(p)
        if (q) n.set('q', q)
        else n.delete('q')
        return n
      },
      { replace: true },
    )
  }, [q, setParams])

  const setScope = (v: SearchScope) =>
    setParams(
      (p) => {
        const n = new URLSearchParams(p)
        if (v === 'all') n.delete('scope')
        else n.set('scope', v)
        n.delete('dk')
        return n
      },
      { replace: true },
    )

  const remember = (s: string) => {
    const next = [s, ...recent.filter((r) => r.toLowerCase() !== s.toLowerCase())].slice(0, 8)
    setRecent(next)
    saveRecent(next)
  }
  const forget = () => (setRecent([]), saveRecent([]))

  useEffect(() => {
    if (!q) return setLibrary({ status: 'idle' })
    const ac = new AbortController()
    setLibrary((s) => (s.status === 'ready' ? s : { status: 'loading' }))
    search(q, ac.signal).then(
      (r) => setLibrary({ status: 'ready', items: normalized(r) }),
      (e: unknown) => !ac.signal.aborted && setLibrary({ status: 'error', message: errorText(e, t('search.failed')) }),
    )
    return () => ac.abort()
  }, [q])

  const scoped = useMemo(() => (library.status === 'ready' ? inScope(library.items, scope) : null), [library, scope])
  const nothing = Boolean(q) && scoped !== null && isEmpty(scoped)
  const placeholder = {
    all: t('search.placeholder.all'),
    movies: t('common.movies'),
    series: t('common.series'),
    music: t('search.placeholder.music'),
    books: t('search.placeholder.books'),
    audiobooks: t('common.audiobooks'),
    comics: t('common.kind.manga'),
  }[scope]
  const commit = () => text.trim().length >= 2 && remember(text.trim())
  // something comes under an empty library's answer: «Найти и добавить», «попросить», or a block that only finds
  const followed = canAdd || asks || (q.length >= 2 && blocks.length > 0)

  return (
    <div className={styles.page}>
      <header className={styles.header}>
        <h1 className={styles.heading}>{t('common.search')}</h1>
        <form
          className={styles.field}
          role="search"
          onSubmit={(e) => {
            e.preventDefault()
            commit()
            inputRef.current?.blur()
          }}
        >
          <TextField
            ref={inputRef}
            type="search"
            label={placeholder}
            hideLabel
            placeholder={placeholder}
            value={text}
            onChange={(e) => setText(e.target.value)}
            onClear={() => (setText(''), inputRef.current?.focus())}
            onBlur={commit}
            autoComplete="off"
            spellCheck={false}
            enterKeyHint="search"
          />
        </form>
        <div className={styles.scope}>
          <SegmentedControl label={t('search.scopeLabel')} segments={scopeSegments()} value={scope} onChange={setScope} row />
        </div>
      </header>

      {!q && (
        <div className={styles.browse}>
          {recent.length > 0 && (
            <section aria-labelledby="recent-title" className={styles.recent}>
              <div className={styles.recentHead}>
                <h2 id="recent-title" className={styles.sectionTitle}>
                  {t('search.recent')}
                </h2>
                <Button variant="plain" size="small" onClick={forget}>
                  {t('search.clear')}
                </Button>
              </div>
              <ul className={styles.recentList}>
                {recent.map((r) => (
                  <li key={r}>
                    <button type="button" className={styles.recentItem} onClick={() => (setText(r), inputRef.current?.focus())}>
                      <Icon name="search" size={16} />
                      <span>{r}</span>
                    </button>
                  </li>
                ))}
              </ul>
            </section>
          )}
          <section aria-labelledby="browse-title">
            <h2 id="browse-title" className={styles.sectionTitle}>
              {t('search.browse')}
            </h2>
            <ul className={styles.tiles}>
              {TILES.map((tile, i) => {
                const src = imageUrl(art[tile.key], 480)
                return (
                  <li key={tile.key} style={{ ['--i' as string]: i }}>
                    <button
                      type="button"
                      className={`${styles.tile} ${scope === tile.scope ? styles.tileOn : ''}`}
                      style={{ background: tile.grad }}
                      aria-pressed={scope === tile.scope}
                      onClick={() => (setScope(tile.scope), inputRef.current?.focus())}
                    >
                      {src && <img className={styles.tileArt} src={src} alt="" loading="lazy" decoding="async" draggable={false} />}
                      <span className={styles.tileTitle}>{t(tile.title)}</span>
                      <Icon name={tile.icon} size={22} strokeWidth={1.8} className={styles.tileIcon} />
                    </button>
                  </li>
                )
              })}
            </ul>
          </section>
          <p className={styles.hint}>{asks ? t('search.hintAsk') : addKnown === undefined ? '\u00a0' : canAdd ? t('search.hintAcquire') : t('search.hint')}</p>
        </div>
      )}

      {q && library.status === 'loading' && <TopSkeleton />}
      {scoped && q && !nothing && <LibraryResults result={scoped} q={q} scope={scope} />}
      {library.status === 'error' && <p className={styles.problem}>{library.message}</p>}

      {/* nothing in the library: the same empty state, shorter when an addon's block (or «попросить») follows */}
      {nothing && (
        <EmptyState
          role="status"
          className={followed ? styles.emptyCompact : undefined}
          icon={<Icon name="search" size={followed ? 32 : 44} strokeWidth={1.4} />}
          title={t('search.nothing')}
          // a pasted link has no spelling to check and no other language (a kid's «Попросить» or an addon's block takes it)
          hint={/^https?:\/\//i.test(q) ? undefined : t('search.nothingHint')}
        />
      )}

      {!kid &&
        q.length >= 2 &&
        blocks.map((b, i) => {
          const Block = b.element
          return (
            <AddonBoundary key={`${b.addonId}:${i}`} addonId={b.addonId} fallback={null}>
              <Block text={text} q={q} scope={scope} nothing={nothing} />
            </AddonBoundary>
          )
        })}
      {asks && q.length >= 2 && <RequestSearch text={text} q={q} scope={scope} nothing={nothing} />}
    </div>
  )
}

function LibraryResults({ result, q, scope }: { result: SearchResult; q: string; scope: SearchScope }) {
  const t = useT()
  const best = topResult(result, q)
  // «Фильмы» / «Сериалы» name the films-and-series section after themselves
  const titleOf = (s: (typeof SECTIONS)[number]) =>
    s.key === 'library' && scope === 'movies' ? t('common.movies') : s.key === 'library' && scope === 'series' ? t('common.series') : t(s.title)
  const shelf = (s: (typeof SECTIONS)[number], cards: Card[]) => {
    const square = cards[0] && isSquareKind(cards[0].kind)
    return <Shelf key={s.key} title={titleOf(s)} cards={cards} variant={square ? 'square' : 'poster'} contained />
  }
  const [allSongs, setAllSongs] = useState(false)
  const songs = result.songs.length > 0 && (
    <section className={styles.songs} aria-labelledby="search-songs">
      <div className={styles.sectionHead}>
        <h2 id="search-songs" className={styles.sectionTitle}>
          {t('common.songs')}
        </h2>
        {result.songs.length > SONGS_BESIDE && (
          <Button variant="plain" size="small" aria-expanded={allSongs} onClick={() => setAllSongs((v) => !v)}>
            {allSongs ? t('common.collapse') : t('search.showAll')}
          </Button>
        )}
      </div>
      <TrackList
        tracks={allSongs ? result.songs : result.songs.slice(0, SONGS_BESIDE)}
        albumArtist=""
        variant="songs"
        subtitle="both"
        label={t('common.songs')}
        onPlay={(i) => audio.play(songItems(result.songs), i, { shuffle: false })}
      />
    </section>
  )
  // no songs: the next matches beside the best one, so the top row is never half empty
  const others = SECTIONS.flatMap((s) => result[s.key]).filter((c) => c !== best)
  const side = songs || (best && others.length > 0 && <MoreResults cards={others.slice(0, MORE_RESULTS)} />)
  // a kind with a few items is a small section; neighbouring ones share a row
  // instead of each taking a full-width rail
  const rows: ReactNode[] = []
  let few: ReactNode[] = []
  const flush = () => {
    if (few.length) rows.push(<div key={`few-${rows.length}`} className={styles.few}>{few}</div>)
    few = []
  }
  for (const s of SECTIONS) {
    // the best match is the card above: not shown again in its kind
    const cards = result[s.key].filter((c) => c !== best)
    if (cards.length === 0) continue
    if (cards.length <= FEW) few.push(<FewSection key={s.key} title={titleOf(s)} cards={cards} />)
    else {
      flush()
      rows.push(shelf(s, cards))
    }
  }
  flush()
  return (
    <div className={`${styles.results} ${styles.enter}`}>
      {/* the top row: the best match beside the songs or the next matches (Music app) */}
      {(best || side) && (
        <div className={[styles.top, best ? '' : styles.listOnly, allSongs && songs ? styles.expanded : ''].filter(Boolean).join(' ')}>
          {/* a new result is a new card: no busy state or failed artwork carried over */}
          {best && <TopResult key={`${best.kind}-${best.id}`} card={best} />}
          {side}
        </div>
      )}
      {/* then the kinds: a rail each, sized by its shape (posters, squares, circles) */}
      <div className={styles.rails}>{rows}</div>
    </div>
  )
}

/** A kind with at most this many results is a small section (sharing a row), not a rail. */
const FEW = 3
/** «Ещё совпадения» beside the best match: this many rows (the card is as tall as five). */
const MORE_RESULTS = 5
/** Songs beside the best match until «Показать все»: the card is as tall as these. */
const SONGS_BESIDE = 5

function FewSection({ title, cards }: { title: string; cards: Card[] }) {
  const id = useId()
  const square = cards[0] && isSquareKind(cards[0].kind)
  return (
    <section className={square ? styles.fewSquare : styles.fewPoster} aria-labelledby={id}>
      <h2 id={id} className={styles.sectionTitle}>
        {title}
      </h2>
      <ul className={styles.fewCards}>
        {cards.map((c) => (
          <li key={`${c.kind}-${c.id}`}>
            <MediaCard card={c} variant={square ? 'square' : 'poster'} />
          </li>
        ))}
      </ul>
    </section>
  )
}

/** The next matches as compact rows (a thumbnail, the title, the kind): the top row's other half when there are no songs. */
function MoreResults({ cards }: { cards: Card[] }) {
  const t = useT()
  return (
    <section className={styles.songs} aria-labelledby="search-more">
      <h2 id="search-more" className={styles.sectionTitle}>
        {t('search.moreResults')}
      </h2>
      <ul className={styles.moreList}>
        {cards.map((c) => {
          const sub = [kindLabel(c.kind), c.subtitle || (c.year ? String(c.year) : '')].filter(Boolean).join(' · ')
          return (
            <li key={`${c.kind}-${c.id}`}>
              <Link to={cardHref(c)} className={styles.moreRow}>
                <span className={`${styles.moreThumb} ${isSquareKind(c.kind) ? styles.square : ''}`}>
                  <Artwork src={c.poster || c.backdrop} width={48} fallback={<Icon name={KIND_ICON[c.kind] ?? 'film'} size={16} />} />
                </span>
                <span className={styles.moreText}>
                  <span className={styles.moreTitle}>{c.title}</span>
                  {sub && <span className={styles.moreSub}>{sub}</span>}
                </span>
              </Link>
            </li>
          )
        })}
      </ul>
    </section>
  )
}

/** What the top result's one action does: play music, watch a film or series, else open the item. */
type TopAction = { kind: 'listen' } | { kind: 'watch'; to: string } | { kind: 'open'; to: string }
function topAction(card: Card): TopAction {
  if (card.kind === 'album' || card.kind === 'artist') return { kind: 'listen' }
  // only what the server has: a title still downloading (or not there) opens its page
  if ((card.kind === 'movie' || card.kind === 'series') && card.id > 0 && card.onServer && !card.pending) return { kind: 'watch', to: `/watch/${card.id}` }
  return { kind: 'open', to: cardHref(card) }
}

/** The songs «Слушать» plays: an album's, or an artist's top songs. */
async function songsOf(card: Card, signal: AbortSignal): Promise<Song[]> {
  if (card.kind === 'album') return (await getAlbum(card.id, signal)).tracks
  if (card.kind === 'artist') return (await getArtist(card.id, signal)).topTracks
  return []
}

/** The artwork's shape: an artist is round, music square, the rest keeps its poster (books their spine). */
const artShape = (kind: string) => (kind === 'artist' ? 'round' : isSquareKind(kind) ? 'square' : isBookKind(kind) ? 'book' : 'poster')

/**
 * «Лучшее совпадение»: a compact card — the artwork, the name and its kind,
 * one primary action — as tall as the songs beside it (Music app). The name
 * is the card's link, so the whole card opens the item.
 */
function TopResult({ card }: { card: Card }) {
  const t = useT()
  const navigate = useNavigate()
  const src = imageUrl(card.poster || card.backdrop, 480)
  const [failed, setFailed] = useState(false)
  const [busy, setBusy] = useState(false)
  const href = cardHref(card)
  const shape = artShape(card.kind)
  const sub = [kindLabel(card.kind), card.subtitle || (card.year ? String(card.year) : '')].filter(Boolean).join(' · ')
  const action = topAction(card)
  // nothing to play (or the server failed): the item's page has the rest
  // a card that is gone (another query) neither plays nor navigates. A layout
  // effect's clean-up: it runs in the commit that takes the card off the
  // screen, where a passive one would wait for a later task, and an answer
  // landing in that gap would still play
  const pending = useRef<AbortController | null>(null)
  useLayoutEffect(() => () => pending.current?.abort(), [])
  const listen = () => {
    pending.current?.abort()
    const ac = new AbortController()
    pending.current = ac
    setBusy(true)
    songsOf(card, ac.signal)
      .then(
        (songs) => {
          if (ac.signal.aborted) return
          if (songs.length > 0) audio.play(songItems(songs), 0, { shuffle: false })
          else navigate(href)
        },
        () => !ac.signal.aborted && navigate(href),
      )
      .finally(() => !ac.signal.aborted && setBusy(false))
  }
  return (
    <section className={styles.topSection} aria-labelledby="best-match">
      <h2 id="best-match" className={styles.sectionTitle}>
        {t('search.bestMatch')}
      </h2>
      <Surface padding="lg" className={styles.topCard}>
        <span className={styles.topArt} data-shape={shape}>
          {src && !failed ? (
            <img src={src} alt="" onError={() => setFailed(true)} />
          ) : (
            <Icon name={KIND_ICON[card.kind] ?? (shape === 'square' || shape === 'round' ? 'music' : 'film')} size={36} />
          )}
        </span>
        <div className={styles.topFoot}>
          <div className={styles.topText}>
            <Link to={href} className={styles.topName}>
              {card.title}
            </Link>
            {sub && <p className={styles.topKind}>{sub}</p>}
          </div>
          <div className={styles.topAction}>
            {action.kind === 'listen' ? (
              <Button size="small" icon="play" loading={busy} onClick={listen}>
                {t('common.listen')}
              </Button>
            ) : (
              <ButtonLink size="small" icon={action.kind === 'watch' ? 'play' : undefined} to={action.to}>
                {action.kind === 'watch' ? t('common.watch') : t('search.open')}
              </ButtonLink>
            )}
          </div>
        </div>
      </Surface>
    </section>
  )
}

/** The top row's shape while the library answers (first search only; later ones keep the last answer). */
function TopSkeleton() {
  const t = useT()
  return (
    <div className={`${styles.results} ${styles.late}`} role="status" aria-busy="true">
      <span className="visually-hidden">{t('search.loading')}</span>
      <div className={`${styles.top} ${styles.topSkeleton}`}>
        <div className={styles.topSection}>
          <Skeleton tone="soft" className={`${styles.skeletonLine} ${styles.skeletonTitle}`} />
          <Surface padding="lg" className={styles.topCard}>
            <span className={styles.topArt} data-shape="square" />
            <div className={styles.topFoot}>
              <div className={`${styles.topText} ${styles.skeletonText}`}>
                <Skeleton tone="soft" className={`${styles.skeletonLine} ${styles.w60} ${styles.lineTall}`} />
                <Skeleton tone="soft" className={`${styles.skeletonLine} ${styles.w35}`} />
              </div>
            </div>
          </Surface>
        </div>
        <div className={styles.songs}>
          <Skeleton tone="soft" className={`${styles.skeletonLine} ${styles.skeletonTitle}`} />
          <ul className={styles.skeletonRows}>
            {[0, 1, 2, 3, 4].map((i) => (
              <li key={i}>
                <Skeleton tone="soft" className={styles.skeletonThumb} />
                <span className={styles.skeletonText}>
                  <Skeleton tone="soft" className={styles.skeletonLine} style={{ width: `${55 - i * 6}%` }} />
                  <Skeleton tone="soft" className={`${styles.skeletonLine} ${styles.w30}`} />
                </span>
              </li>
            ))}
          </ul>
        </div>
      </div>
    </div>
  )
}
