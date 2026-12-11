// An addon's own page: /addons/<addonId>/<path> draws the route the addon
// registered under that path (not for kids), with the values of its
// `:name` segments (the element's `params`, and the addon's useParams()).
// A page is drawn inside the app's shell, in a frame the app draws
// (useAddonPageFrame: «Управление» for the pages its tiles open, else the
// plain page frame; the page draws none of its own); a `fullWindow` route over the
// whole window (the shell draws none of itself around it:
// useFullWindowAddon), in a Suspense of the player's black fallback (its
// ui.Player loads on the first render). While the addons are still loading
// it waits; an addon without such a page gets the plain «not here» screen,
// and one that throws a notice.
import { Suspense, useEffect, useMemo } from 'react'
import { useLocation, useParams } from 'react-router'
import { APP_NAME } from '../brand'
import { useT } from '../i18n'
import { useAddonsLoading } from '../addons/registry'
import { AddonRouteParams } from '../addons/routeParams'
import { AddonBoundary, addonRest, useAddonLabel, useAddonPageFrame, useAddonRoute } from '../addons/slots'
import { ManageFrame, PageFrame } from './manage/Manage'
import { ComingSoon } from './ComingSoon'
import { Spinner } from '../ui/Spinner'
import appStyles from '../app/App.module.css'

export default function AddonPage() {
  const t = useT()
  const { addonId = '' } = useParams()
  const rest = addonRest(useLocation().pathname, addonId)
  const found = useAddonRoute(addonId, rest)
  const loading = useAddonsLoading()
  const label = useAddonLabel(addonId)
  const frame = useAddonPageFrame(addonId, rest)
  // the title is a key of the addon's strings
  const title = found ? label(found.route.title) : ''
  // the values as one object that stays while they do (the addons' registry
  // changing re-matches the route, but a page may keep its params in effect deps)
  const key = JSON.stringify(found?.params ?? {})
  const params = useMemo<Readonly<Record<string, string>>>(() => JSON.parse(key), [key])
  useEffect(() => {
    if (title) document.title = `${title} — ${APP_NAME}`
  }, [title])
  if (!found) {
    if (loading) {
      return (
        <div className={appStyles.loading} aria-busy="true" aria-label={t('common.loading')}>
          <Spinner size="lg" />
        </div>
      )
    }
    return <ComingSoon title={t('app.notFound.title')} icon="info" text={t('addons.pageMissing')} />
  }
  const Element = found.route.element
  // a new page of the addon starts with a fresh boundary
  const page = (
    <AddonBoundary key={`${addonId}/${rest}`} addonId={addonId}>
      <AddonRouteParams.Provider value={params}>
        <Element params={params} />
      </AddonRouteParams.Provider>
    </AddonBoundary>
  )
  if (!found.route.fullWindow) {
    if (frame.kind === 'manage') return <ManageFrame nested={frame.nested}>{page}</ManageFrame>
    return <PageFrame>{page}</PageFrame>
  }
  return <Suspense fallback={<div className={appStyles.playerFallback} />}>{page}</Suspense>
}
