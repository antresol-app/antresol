// Shared body of «Фильмы» and «Сериалы»: a large title, a segmented sort
// control (kept in the URL) and a poster grid that loads more as you scroll.
import { APP_NAME } from '../brand'
import { useEffect, useMemo, type ReactNode } from 'react'
import { useSearchParams } from 'react-router'
import { getItems } from '../api/client'
import type { Card, ItemSort } from '../api/types'
import { Button } from '../ui/Button'
import { RescanLink } from '../components/RescanLink'
import { EmptyStateActions } from '../components/EmptyStateActions'
import { Icon } from '../components/Icon'
import { PosterGrid, PosterGridSkeleton } from '../components/PosterGrid'
import { LibraryTools, MineEmpty } from '../components/LibraryScopeMenu'
import { SegmentedControl, type Segment } from '../ui/SegmentedControl'
import { useLibraryScope } from '../state/libraryScope'
import { usePendingCards, withPending } from '../state/pendingCards'
import { useSession } from '../state/session'
import { usePagedList } from '../state/usePagedList'
import styles from './Browse.module.css'
import { t as tr, useT } from '../i18n'
import { LoadFailed } from '../components/LoadFailed'
import { EmptyState } from '../ui/EmptyState'

const PAGE = 120

const sorts = (): Segment<ItemSort>[] => [
  { value: 'recent', label: tr('browse.sort.recent'), short: tr('browse.sort.recentShort') },
  { value: 'title', label: tr('browse.sort.title'), short: tr('browse.sort.titleShort') },
  { value: 'year', label: tr('browse.sort.year'), short: tr('browse.sort.year') },
]

const isSort = (v: string | null): v is ItemSort => v === 'recent' || v === 'title' || v === 'year'

export interface BrowseProps {
  kind: 'movie' | 'series'
  title: string
  emptyTitle: string
  /** More of the page's tools after the sort («Календарь» on «Сериалы»). */
  tools?: ReactNode
}

export function Browse({ kind, title, emptyTitle, tools }: BrowseProps) {
  const t = useT()
  const { user } = useSession()
  const [params, setParams] = useSearchParams()
  const raw = params.get('sort')
  const sort: ItemSort = isSort(raw) ? raw : 'recent'
  const { scope } = useLibraryScope()
  const { state, load, loadMore, moreError, sentinel } = usePagedList<Card>((offset, limit, signal) => getItems(kind, { sort, limit, offset, scope }, signal), [kind, sort, scope], {
    page: PAGE,
    failed: tr('common.loadFailed'),
    moreFailed: tr('browse.loadMoreFailed'),
  })
  const pending = usePendingCards()
  const items = useMemo(() => (state.status === 'ready' ? withPending(state.items, pending, [kind]) : []), [state, pending, kind])

  useEffect(() => {
    document.title = `${title} — ${APP_NAME}`
  }, [title])


  const setSort = (v: ItemSort) => {
    const next = new URLSearchParams(params)
    if (v === 'recent') next.delete('sort')
    else next.set('sort', v)
    setParams(next, { replace: true })
  }

  return (
    <div className={styles.page}>
      <header className={styles.header}>
        <h1 className={styles.title}>{title}</h1>
        <LibraryTools>
          <SegmentedControl label={t('common.sort')} segments={sorts()} value={sort} onChange={setSort} />
          {tools}
        </LibraryTools>
      </header>

      {state.status === 'loading' && (
        <div aria-busy="true" aria-label={t('common.loading')}>
          <PosterGridSkeleton />
        </div>
      )}

      {state.status === 'error' && (
        <LoadFailed title={t('common.loadFailed')} message={state.message} retry={t('common.retry')} onRetry={() => load()} />
      )}

      {state.status === 'ready' && items.length === 0 && scope === 'mine' && <MineEmpty />}

      {state.status === 'ready' && items.length === 0 && scope !== 'mine' && (
        <EmptyState
          icon={<Icon name={kind === 'movie' ? 'film' : 'tv'} size={48} strokeWidth={1.4} />}
          title={emptyTitle}
          hint={user?.isKid ? t('browse.emptyKid') : user?.isAdmin ? t('browse.emptyAdmin') : t('browse.emptyOthers')}
          actions={
            user?.isAdmin && (
              <>
                <RescanLink variant="secondary" />
                <EmptyStateActions scope="video" variant="secondary" />
              </>
            )
          }
        />
      )}

      {state.status === 'ready' && items.length > 0 && (
        <>
          <PosterGrid cards={items} label={title} />
          {moreError ? (
            <div className={styles.moreError} role="alert">
              <span>{moreError}</span>
              <Button variant="secondary" size="small" onClick={loadMore}>
                {t('common.retry')}
              </Button>
            </div>
          ) : (
            <div ref={sentinel} className={styles.sentinel} aria-hidden />
          )}
        </>
      )}
    </div>
  )
}
