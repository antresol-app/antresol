// /together/<id>: where an invitation's link lands (Telegram's «Присоединиться»,
// whose button takes only an http(s) address). On a phone or a tablet it
// tries the app first (antresol://together/<id>, which the iOS and Android
// apps open); when the page is still in front a moment later, the app is not
// there and the invitation is joined here, in the web player. A computer
// joins here at once. The page itself needs no session: the app may be
// signed in where the browser is not. Joining (/together/<id>/join) is
// behind the sign-in, which comes back to it.
import { useCallback, useEffect, useState } from 'react'
import { Navigate, useNavigate, useParams, useSearchParams } from 'react-router'
import { ApiError, getTogetherSession } from '../api/client'
import { Icon } from '../components/Icon'
import { useT } from '../i18n'
import { Button } from '../ui/Button'
import { EmptyState } from '../ui/EmptyState'
import { Spinner } from '../ui/Spinner'
import styles from './JoinLink.module.css'

/** How long the page waits for the app to take over before it joins in the browser. */
export const APP_WAIT_MS = 2000

/** The app's address of a session. */
export const appLink = (id: number) => `antresol://together/${id}`

/** A phone or a tablet: one of them may have the app (an iPad says it is a Mac, with a touch screen). */
export function hasApp(ua = navigator.userAgent, touch = navigator.maxTouchPoints ?? 0): boolean {
  return /iPhone|iPad|iPod|Android/i.test(ua) || (/Macintosh/.test(ua) && touch > 1)
}

/** Opens an address the browser hands to an app (a seam for the tests). */
export const external = { open: (url: string) => window.location.assign(url) }

const sessionId = (raw: string | undefined) => {
  const n = Number(raw)
  return Number.isSafeInteger(n) && n > 0 ? n : 0
}

export function TogetherLink() {
  const t = useT()
  const id = sessionId(useParams().id)
  const navigate = useNavigate()
  // ?web=1: straight to the browser (a link that should not try the app)
  const [search] = useSearchParams()
  const tryApp = hasApp() && search.get('web') !== '1'
  const join = useCallback(() => navigate(`/together/${id}/join`, { replace: true }), [navigate, id])
  // the page went to the background: the app took the link
  const [left, setLeft] = useState(false)

  useEffect(() => {
    if (!id) return
    if (!tryApp) {
      join()
      return
    }
    let hidden = false
    const onVisibility = () => {
      if (document.visibilityState === 'hidden') {
        hidden = true
        setLeft(true)
      }
    }
    document.addEventListener('visibilitychange', onVisibility)
    external.open(appLink(id))
    const timer = window.setTimeout(() => {
      if (!hidden) join()
    }, APP_WAIT_MS)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [id, tryApp, join])

  if (!id) return <Navigate to="/" replace />
  if (!tryApp) return null
  return (
    <main className={styles.page}>
      <EmptyState
        as="h1"
        icon={<Icon name="together" size={48} strokeWidth={1.4} />}
        title={left ? t('wt.link.opened') : t('wt.link.opening')}
        hint={t('wt.link.hint')}
        actions={
          <div className={styles.actions}>
            <Button onClick={() => external.open(appLink(id))}>{t('wt.link.app')}</Button>
            <Button variant="secondary" onClick={join}>
              {t('wt.link.web')}
            </Button>
          </div>
        }
      />
    </main>
  )
}

/** /together/<id>/join (signed in): the session's title in the player, joined; an invitation that no longer stands says so. */
export function TogetherJoin() {
  const t = useT()
  const id = sessionId(useParams().id)
  const navigate = useNavigate()
  const [failed, setFailed] = useState<'gone' | 'error' | null>(null)
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    if (!id) return
    const ac = new AbortController()
    getTogetherSession(id, ac.signal).then(
      (s) => navigate(`/watch/${s.item.id}?together=${id}`, { replace: true }),
      (e: unknown) => {
        if (ac.signal.aborted) return
        setFailed(e instanceof ApiError && [403, 404, 410].includes(e.status) ? 'gone' : 'error')
      },
    )
    return () => ac.abort()
  }, [id, navigate, attempt])

  if (!id) return <Navigate to="/" replace />
  if (!failed)
    return (
      <div className={styles.joining} role="status">
        <Spinner size="lg" label={t('wt.link.joining')} />
      </div>
    )
  return (
    <EmptyState
      as="h1"
      role="alert"
      icon={<Icon name="together" size={48} strokeWidth={1.4} />}
      title={failed === 'gone' ? t('wt.link.gone') : t('wt.joinFailed')}
      hint={failed === 'gone' ? t('wt.link.goneHint') : undefined}
      actions={
        <div className={styles.actions}>
          {failed === 'error' && (
            <Button
              onClick={() => {
                setFailed(null)
                setAttempt((n) => n + 1)
              }}
            >
              {t('common.retry')}
            </Button>
          )}
          <Button variant="secondary" onClick={() => navigate('/', { replace: true })}>
            {t('common.home')}
          </Button>
        </div>
      }
    />
  )
}
