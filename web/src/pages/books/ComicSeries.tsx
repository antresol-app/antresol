// A manga or comic series: the series cover, title, author, «N томов»,
// «Читать» / «Продолжить: Том 3», «На это устройство» (every volume saved
// offline), then the volumes as a grid of covers with
// a read bar. A volume opens in the reader (/read/:id).
import { Artwork } from '../../ui/Artwork'
import { APP_NAME } from '../../brand'
import { useCallback, useEffect, useRef, useState } from 'react'
import { Link, Navigate, useNavigate, useParams } from 'react-router'
import { addToWatchlist, ApiError, getBook, imageUrl, removeFromWatchlist, errorText } from '../../api/client'
import { useEventReload } from '../../state/useEventReload'
import type { BookDetail, VolumeCard } from '../../api/types'
import { Button, ButtonLink } from '../../ui/Button'
import { Menu } from '../../ui/Menu'
import { OfflineMenuItems, OfflineStatus } from '../../offline/OfflineMenu'
import { useIsCompact } from '../../state/useMediaQuery'
import { FamilyProgress, useFamily } from '../../components/FamilyProgress'
import { WatchedMark, dimClass } from '../../components/WatchedMark'
import { useSession } from '../../state/session'
import { DeleteItem, DeleteItemSheet, useLeaveDeleted } from '../../components/DeleteItem'
import { HeaderMenu } from '../../components/HeaderMenu'
import { InlineError } from '../../ui/InlineError'
import { LoadFailed } from '../../components/LoadFailed'
import styles from './ComicSeries.module.css'
import { formatPercent, useT } from '../../i18n'

type State = { status: 'loading' } | { status: 'error'; message: string; gone?: boolean } | { status: 'ready'; book: BookDetail }

/** A volume counts as read from this share on (the server's «прочитано»). */
const READ = 0.98

/**
 * The volume to open and whether it continues: the last one started and not
 * finished; else the one after the last finished; else the first.
 */
export function nextVolume(volumes: VolumeCard[]): { volume: VolumeCard; resume: boolean } | null {
  if (volumes.length === 0) return null
  for (let i = volumes.length - 1; i >= 0; i--) {
    const p = volumes[i]!.progress
    if (p > 0 && p < READ) return { volume: volumes[i]!, resume: true }
  }
  let last = -1
  volumes.forEach((v, i) => {
    if (v.progress >= READ) last = i
  })
  if (last >= 0 && last + 1 < volumes.length) return { volume: volumes[last + 1]!, resume: true }
  return { volume: volumes[0]!, resume: false }
}

const volumeName = (v: VolumeCard) => v.subtitle || v.title

function Volume({ v }: { v: VolumeCard }) {
  const t = useT()
  const [failed, setFailed] = useState(false)
  const src = imageUrl(v.poster, 480)
  const pct = Math.round(Math.min(1, Math.max(0, v.progress)) * 100)
  const read = v.progress >= READ
  return (
    <li>
      <Link to={`/read/${v.id}`} className={styles.volume}>
        <span className={styles.art}>
          {src && !failed ? (
            <img src={src} alt="" className={read ? dimClass : undefined} loading="lazy" decoding="async" draggable={false} onError={() => setFailed(true)} />
          ) : (
            <span className={[styles.artFallback, read ? dimClass : ''].filter(Boolean).join(' ')}>{volumeName(v)}</span>
          )}
          {read && <WatchedMark label={t('books.comic.read')} />}
          {pct > 0 && !read && (
            <span className={styles.bar} aria-hidden>
              <span style={{ width: `${pct}%` }} />
            </span>
          )}
        </span>
        <span className={styles.vname}>{volumeName(v)}</span>
        <span className={styles.vmeta}>
          {read ? t('books.comic.read') : pct > 0 ? formatPercent(pct) : v.pages > 0 ? t('books.comic.pages', { count: v.pages }) : ''}
        </span>
      </Link>
    </li>
  )
}

export function ComicSeries() {
  const t = useT()
  const { id = '' } = useParams()
  const seriesId = Number(id)
  const compact = useIsCompact()
  const [state, setState] = useState<State>({ status: 'loading' })
  const [busy, setBusy] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [actionError, setActionError] = useState('')
  const abortRef = useRef<AbortController | null>(null)
  const navigate = useNavigate()
  const { user } = useSession()
  const leave = useLeaveDeleted()
  const family = useFamily(seriesId, !user?.isKid)

  const load = useCallback(
    (quiet = false) => {
      abortRef.current?.abort()
      const ac = new AbortController()
      abortRef.current = ac
      if (!quiet) setState({ status: 'loading' })
      getBook(seriesId, ac.signal)
        .then((book) => setState({ status: 'ready', book }))
        .catch((e: unknown) => {
          if (ac.signal.aborted || quiet) return
          setState({
            status: 'error',
            gone: e instanceof ApiError && e.status === 404,
            message: e instanceof ApiError ? (e.status === 404 ? t('books.comic.notInLibrary') : e.message) : t('books.comic.loadFailed'),
          })
        })
    },
    [seriesId, t],
  )

  useEffect(() => {
    load()
    return () => abortRef.current?.abort()
  }, [load])

  useEventReload(() => load(true), ['library.updated'])

  const title = state.status === 'ready' ? state.book.card.title : ''
  useEffect(() => {
    document.title = `${title || t('common.mangaComics')} — ${APP_NAME}`
  }, [title, t])

  if (state.status === 'loading') {
    return (
      <div className={styles.page} aria-busy="true" aria-label={t('common.loading')}>
        <div className={styles.top}>
          <div className={`${styles.cover} ${styles.skeleton}`} />
        </div>
      </div>
    )
  }

  if (state.status === 'error') {
    return (
      <div className={styles.page}>
        <LoadFailed
          as="h1"
          icon="book"
          title={t('books.comic.openFailed')}
          message={state.message}
          retry={t('common.retry')}
          onRetry={() => load()}
          actions={
            state.gone ? (
              <ButtonLink to="/books" variant="secondary">
                {t('books.toBooks')}
              </ButtonLink>
            ) : undefined
          }
        />
      </div>
    )
  }

  const b = state.book
  if (b.kind === 'book') return <Navigate to={`/books/${b.card.id}`} replace />
  if (b.kind === 'audiobook') return <Navigate to={`/books/audiobook/${b.card.id}`} replace />
  if (b.kind === 'comic_volume') return <Navigate to={`/read/${b.card.id}`} replace />

  const next = nextVolume(b.volumes)
  const n = b.volumes.length

  const toggleWant = () => {
    const want = !b.want
    setBusy(true)
    setActionError('')
    setState({ status: 'ready', book: { ...b, want } })
    ;(want ? addToWatchlist(b.card.id) : removeFromWatchlist(b.card.id))
      .catch((e: unknown) => {
        setState((s) => (s.status === 'ready' ? { status: 'ready', book: { ...s.book, want: !want } } : s))
        setActionError(errorText(e, t('books.listChangeFailed')))
      })
      .finally(() => setBusy(false))
  }

  const canDelete = !!user?.isAdmin && !user.isKid && n > 0
  const onDeleted = () => leave('/books')
  // «На это устройство»: its own menu on a wide screen, in «⋯» on a phone
  const toDevice = (close: (focus?: boolean) => void) => <OfflineMenuItems target={{ kind: 'comic', id: b.card.id }} close={close} />

  return (
    <div className={styles.page}>
      <header className={styles.top}>
        <div className={styles.cover}>
          <Artwork
            src={b.card.poster}
            width={260}
            sizes="clamp(190px, 19vw, 260px)"
            eager
            fallback={
              <span className={styles.coverFallback}>
                <span>{b.card.title}</span>
              </span>
            }
          />
        </div>
        <div className={styles.info}>
          <p className={styles.eyebrow}>{b.direction === 'ltr' ? t('common.kind.comic') : t('common.kind.manga')}</p>
          <h1 className={styles.title}>{b.card.title}</h1>
          {b.authors.length > 0 && <p className={styles.authors}>{b.authors.join(', ')}</p>}
          <p className={styles.meta}>{[t('books.comic.volumes', { count: n }), b.year > 0 ? String(b.year) : ''].filter(Boolean).join(' · ')}</p>
          <div className={styles.actions}>
            {next && (
              <ButtonLink to={`/read/${next.volume.id}`} icon="book" className={styles.read}>
                {next.resume ? t('books.comic.continueVolume', { volume: volumeName(next.volume) }) : t('common.read')}
              </ButtonLink>
            )}
            <Button variant="secondary" icon={b.want ? 'check' : 'plus'} aria-pressed={b.want} className={styles.want} disabled={busy} onClick={toggleWant}>
              {b.want ? t('books.inList') : t('books.wantToRead')}
            </Button>
            {!compact && n > 0 && (
              <Menu
                label={t('common.toDevice')}
                placement="bottom-end"
                trigger={(p) => (
                  <Button {...p} variant="secondary" icon="download">
                    {t('common.toDevice')}
                  </Button>
                )}
              >
                {toDevice}
              </Menu>
            )}
            {!compact && canDelete && <DeleteItem itemId={b.card.id} title={b.card.title} onDeleted={onDeleted} />}
          </div>
          {compact && n > 0 && (
            <HeaderMenu label={t('comp.card.actions', { title: b.card.title })} onDelete={canDelete ? () => setDeleting(true) : undefined}>
              {toDevice}
            </HeaderMenu>
          )}
          {deleting && <DeleteItemSheet itemId={b.card.id} title={b.card.title} onClose={() => setDeleting(false)} onDeleted={onDeleted} />}
          <FamilyProgress members={family} kind="comic" onOpen={(m) => navigate(`/read/${m.itemId}`)} />
          <OfflineStatus target={{ kind: 'comic', id: b.card.id }} />
          {actionError && (
            <InlineError className={styles.error}>
              {actionError}
            </InlineError>
          )}
          {b.description && <p className={styles.description}>{b.description}</p>}
        </div>
      </header>

      {n > 0 && (
        <section aria-labelledby="volumes-heading">
          <h2 id="volumes-heading" className={styles.heading}>
            {t('books.comic.volumesHeading')}
          </h2>
          <ul className={styles.grid} aria-label={t('books.comic.volumesHeading')}>
            {b.volumes.map((v) => (
              <Volume key={v.id} v={v} />
            ))}
          </ul>
        </section>
      )}
    </div>
  )
}
