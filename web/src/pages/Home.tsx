// Главная: featured hero carousel and shelves («Продолжить», «Слушали
// недавно» (square tiles), «Читаю сейчас», «Недавно добавленные фильмы»,
// «Новые серии», «Хочу посмотреть») in the server's order, and «Скоро
// выйдет» (the calendar's next days, UpcomingShelf). Refreshes itself
// when the library changes. In «Моя медиатека» the hero and the «recently
// added» shelves keep the profile's own titles (the others are its own
// anyway); the picker is in the profile menu and on the section pages.
import { APP_NAME } from '../brand'
import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { getHome, errorText } from '../api/client'
import type { CardKind, Home as HomeData, Shelf as ShelfData } from '../api/types'
import { isSquareKind } from '../components/Card'
import { RescanLink } from '../components/RescanLink'
import { EmptyStateActions } from '../components/EmptyStateActions'
import { Hero } from '../components/Hero'
import { Icon } from '../components/Icon'
import { MineEmpty } from '../components/LibraryScopeMenu'
import { ScreenTimeChip } from '../components/ScreenTimeChip'
import { Shelf } from '../components/Shelf'
import { OnAirShelf } from './tv/OnAirShelf'
import { UpcomingShelf } from './UpcomingShelf'
import { answerSlot, forgetAnswer, lastAnswer, rememberAnswer } from '../state/lastAnswer'
import { useEventReload } from '../state/useEventReload'
import { useLibraryScope } from '../state/libraryScope'
import { usePendingCards, withPending } from '../state/pendingCards'
import { useSession } from '../state/session'
import styles from './Home.module.css'
import { t as tr, useT } from '../i18n'
import { LoadFailed } from '../components/LoadFailed'
import { EmptyState } from '../ui/EmptyState'

type State = { status: 'loading' } | { status: 'error'; message: string } | { status: 'ready'; data: HomeData }

const SEE_ALL: Record<string, string> = {
  'recent-movies': '/movies',
  'recent-series': '/series',
  'recently-played': '/music',
  reading: '/books',
  'tracked-new': '/calendar',
}

/** The shelves that show titles still downloading, and of which kinds. */
const PENDING: Record<string, CardKind[]> = { 'recent-movies': ['movie'], 'recent-series': ['series'] }

/** The shelves that carry positions: «Продолжить» (a card's link may resume at its second) and «Смотрят дома» (other profiles' progress, which they may hide at any time). */
const POSITION_SHELVES = new Set(['continue', 'family'])

/**
 * What is kept of an answer for the next visit (state/lastAnswer): nothing
 * that carries a position. Those shelves, and any card that would resume
 * at a point, come only with the fresh answer; the rest (the hero, the
 * library's shelves) links to pages that ask the server themselves.
 */
export function positionFree(data: HomeData): HomeData {
  return {
    ...data,
    shelves: data.shelves
      .filter((s) => !POSITION_SHELVES.has(s.id))
      .map((s) => ({ ...s, cards: s.cards.filter((c) => !c.resumeSec) })),
  }
}

function shelfVariant(s: ShelfData) {
  if (s.id === 'continue') return 'continue'
  if (s.id === 'family') return 'wide'
  if (s.id === 'recently-played') return 'square'
  return s.cards[0] && isSquareKind(s.cards[0].kind) ? 'square' : 'poster'
}

export function Home() {
  const t = useT()
  const { user } = useSession()
  const { scope } = useLibraryScope()
  // back to the tab: its last answer at once, then a quiet refresh (state/lastAnswer)
  const answerKey = `home ${scope}`
  const [state, setState] = useState<State>(() => {
    const hit = lastAnswer<HomeData>(answerKey)
    return hit ? { status: 'ready', data: hit } : { status: 'loading' }
  })
  const revisit = useRef(state.status === 'ready').current
  const abortRef = useRef<AbortController | null>(null)
  const pending = usePendingCards()

  // kept: the refresh of a kept answer (a revisit); when it fails the kept
  // answer is forgotten and the error shows, as on a first visit
  const load = useCallback((quiet = false, kept = false) => {
    abortRef.current?.abort()
    const ac = new AbortController()
    abortRef.current = ac
    if (!quiet) setState({ status: 'loading' })
    const slot = answerSlot(`home ${scope}`)
    getHome(ac.signal, scope)
      .then((data) => {
        rememberAnswer(slot, positionFree(data))
        setState({ status: 'ready', data })
      })
      .catch((e: unknown) => {
        if (ac.signal.aborted) return
        // A background refresh never replaces content fetched in this visit.
        if (quiet && !kept) return
        if (kept) forgetAnswer(`home ${scope}`)
        setState({ status: 'error', message: errorText(e, tr('browse.home.loadFailed')) })
      })
  }, [scope])

  useEffect(() => {
    const hit = lastAnswer<HomeData>(answerKey)
    if (hit) setState((s) => (s.status === 'ready' && s.data === hit ? s : { status: 'ready', data: hit }))
    load(!!hit, !!hit)
    return () => abortRef.current?.abort()
  }, [load, answerKey])

  useEventReload(() => load(true), ['library.updated'])

  useEffect(() => {
    document.title = t('browse.home.documentTitle', { app: APP_NAME })
  }, [t])

  if (state.status === 'loading') return <HomeSkeleton />

  if (state.status === 'error') {
    return (
      <LoadFailed as="h1" inset title={t('browse.home.loadFailed')} message={state.message} retry={t('common.retry')} onRetry={() => load()} />
    )
  }

  const { hero, shelves } = state.data
  const filled = shelves
    .map((s) => (PENDING[s.id] ? { ...s, cards: withPending(s.cards, pending, PENDING[s.id]!) } : s))
    .filter((s) => s.cards.length > 0)

  if (hero.length === 0 && filled.length === 0 && scope === 'mine') return <MineEmpty heading="h1" inset />

  if (hero.length === 0 && filled.length === 0) {
    return (
      <EmptyState
        as="h1"
        inset
        icon={<Icon name="film" size={48} strokeWidth={1.4} />}
        title={user?.isKid ? t('browse.home.emptyKid') : t('browse.home.empty')}
        hint={user?.isKid ? t('browse.emptyKid') : user?.isAdmin ? t('browse.home.emptyAdmin') : t('browse.home.emptyOthers')}
        actions={
          user?.isAdmin && (
            <>
              <RescanLink />
              <EmptyStateActions scope="home" />
            </>
          )
        }
      />
    )
  }

  // «Скоро выйдет» after «Вышло новое», else after the first shelf
  const upcomingAt = Math.max(0, filled.findIndex((s) => s.id === 'tracked-new'))
  // one flat list, each row keyed by what it is: «Сейчас в эфире» and «Скоро
  // выйдет» keep their state (and ask nothing again) when a shelf comes or goes
  // above them
  const rows: ReactNode[] = filled.flatMap((s, i) => [
    <Shelf
      key={s.id}
      title={s.title}
      cards={s.cards}
      variant={shelfVariant(s)}
      onChanged={s.id === 'continue' ? () => load(true) : undefined}
      seeAllTo={SEE_ALL[s.id]}
      priority={i === 0}
    />,
    // the channels on air after the first shelf («Продолжить» when there is one)
    ...(i === 0 ? [<OnAirShelf key="on-air" />] : []),
    ...(i === upcomingAt ? [<UpcomingShelf key="upcoming" />] : []),
  ])
  if (filled.length === 0) rows.push(<UpcomingShelf key="upcoming" />)

  return (
    <div className={styles.home}>
      <h1 className="visually-hidden">{t('common.home')}</h1>
      {hero.length > 0 ? <Hero items={hero} /> : <div className={styles.navSpacer} />}
      {/* the shelves fade in under the hero (the hero's picture is the page's
          first paint: never held back); a revisit draws them as they were */}
      <div className={[styles.shelves, hero.length > 0 ? styles.overlap : '', revisit ? '' : 'enter-fade'].join(' ')}>
        <ScreenTimeChip />
        {rows}
      </div>
    </div>
  )
}

function HomeSkeleton() {
  const t = useT()
  return (
    <div className={styles.home} aria-busy="true" aria-label={t('common.loading')}>
      <div className={styles.heroSkeleton} />
      <div className={`${styles.shelves} ${styles.overlap}`}>
        {[0, 1].map((r) => (
          <div key={r} className={styles.skeletonShelf}>
            <div className={styles.skeletonTitle} />
            <div className={styles.skeletonRow}>
              {Array.from({ length: 8 }, (_, i) => (
                <div key={i} className={styles.skeletonCard} />
              ))}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}
