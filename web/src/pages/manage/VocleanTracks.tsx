// «Настройки сервера → Обработка → Очищенные озвучки → Неподходящие дорожки»:
// the voice-overs the server did not clean, grouped by why — the failed ones
// first (each with its error cut to two lines, the rest behind «Подробнее»,
// and «Повторить»; «Повторить все» on the group), then the not eligible ones
// by reason, the most common first, each group's footnote saying what the
// reason means. A row: the film or «Сериал · S2E6 · Серия», the track
// («Русский · LostFilm · EAC3 · 5.1») and the file. A file whose tracks say no
// language lists them all, with «Указать язык» (TrackLanguages.tsx); the files
// with a language set by hand or heard by the server (said so) come last, to
// put right or take back.
// Its own endpoint (/api/admin/voclean/tracks).
import { useCallback, useEffect, useMemo, useState } from 'react'
import { APP_NAME } from '../../brand'
import { errorText, getVocleanTracks, retryVocleanFailed, retryVocleanTrack } from '../../api/client'
import type { VocleanReason, VocleanTrack } from '../../api/types'
import { Icon } from '../../components/Icon'
import { codecName } from '../../components/optimize/format'
import { fileTitle } from '../../components/optimize/fileText'
import { locale, useT, type Key } from '../../i18n'
import { languageName } from '../../player/timeline'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { ClampedText } from '../../ui/ClampedText'
import { EmptyState } from '../../ui/EmptyState'
import { GroupedSection, ListRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Spinner } from '../../ui/Spinner'
import { SettingsBackLink } from './Manage'
import m from './Manage.module.css'
import { channelLabel, TrackLanguages, trackFacts, trackLanguageName } from './TrackLanguages'

/** Where this page lives, and where its back link leads. */
export const VOCLEAN_TRACKS_PATH = '/manage/settings/processing/voclean'
const BACK = '/manage/settings/processing'

/** How often the list is read again while the page is open (a pass may move tracks). */
export const VOCLEAN_TRACKS_POLL_MS = 15_000
/** How many files waiting for a language (and set by hand) one «Показать ещё» adds. */
export const VOCLEAN_TRACKS_PAGE = 200

type T = ReturnType<typeof useT>

const baseName = (p: string) => p.slice(p.lastIndexOf('/') + 1)

/** The track: «Русский · LostFilm · EAC3 · 5.1» (an external one: «· внешняя»). */
export function trackLine(tr: VocleanTrack, t: T): string {
  const name = tr.trackTitle.trim()
  const parts = [
    languageName(tr.lang),
    tr.studio,
    name && name !== tr.studio && languageName(name) !== languageName(tr.lang) ? name : '',
    codecName(tr.codec),
    channelLabel(tr.channels, t),
    tr.external ? t('settings.voclean.list.external') : '',
  ]
  return parts.filter(Boolean).join(' · ')
}

/** A failed track's tries: «Попыток: 2 · следующая 17 декабря, 10:00», or given up. */
export function triesLine(tr: VocleanTrack, t: T, now = Date.now()): string {
  if (!tr.retryAt) return t('settings.voclean.list.givenUp', { n: tr.fails })
  const at = Date.parse(tr.retryAt)
  if (Number.isNaN(at) || at <= now) return t('settings.voclean.list.triesDue', { n: tr.fails })
  const when = new Date(at).toLocaleString(locale(), { day: 'numeric', month: 'long', hour: '2-digit', minute: '2-digit' })
  return t('settings.voclean.list.tries', { n: tr.fails, when })
}

/** A track waiting for memory: when it is tried next (no try is counted). */
export function waitsLine(tr: VocleanTrack, t: T, now = Date.now()): string {
  const at = Date.parse(tr.retryAt ?? '')
  if (Number.isNaN(at) || at <= now) return t('settings.voclean.list.waitsDue')
  return t('settings.voclean.list.waits', { when: new Date(at).toLocaleString(locale(), { day: 'numeric', month: 'long', hour: '2-digit', minute: '2-digit' }) })
}

export interface ReasonGroup {
  reason: VocleanReason
  tracks: VocleanTrack[]
}

/** The tracks by reason: the failed first, then the files waiting for a language, then the most common reason first (the server's order kept inside a group). */
export function groupByReason(tracks: VocleanTrack[]): ReasonGroup[] {
  const by = new Map<VocleanReason, VocleanTrack[]>()
  for (const tr of tracks) {
    const list = by.get(tr.reason)
    if (list) list.push(tr)
    else by.set(tr.reason, [tr])
  }
  const order = (g: ReasonGroup) => (g.reason === 'failed' ? 0 : g.reason === 'no_language' ? 1 : g.reason === 'other' ? 3 : 2)
  return [...by].map(([reason, list]) => ({ reason, tracks: list })).sort((a, b) => order(a) - order(b) || b.tracks.length - a.tracks.length)
}

const reasonKey = (r: VocleanReason) => `settings.voclean.reason.${r}` as Key

export function VocleanTracks() {
  const t = useT()
  const [tracks, setTracks] = useState<VocleanTrack[] | null>(null)
  const [stated, setStated] = useState<VocleanTrack[]>([])
  // how many files are left out of the two lists, and how many are asked for
  const [more, setMore] = useState({ waiting: 0, stated: 0 })
  const [limit, setLimit] = useState(VOCLEAN_TRACKS_PAGE)
  // the file whose languages are being set
  const [editing, setEditing] = useState<VocleanTrack | null>(null)
  const [error, setError] = useState('')
  const [problem, setProblem] = useState('')
  const [done, setDone] = useState('')
  // the track being retried ("file/index"), or 'all'
  const [busy, setBusy] = useState('')

  useEffect(() => {
    document.title = `${t('settings.voclean.list.title')} — ${APP_NAME}`
  }, [t])
  const load = useCallback(
    (signal?: AbortSignal) =>
      getVocleanTracks(limit, signal).then(
        (r) => {
          setTracks(r.tracks)
          setStated(r.stated ?? [])
          setMore({ waiting: r.more ?? 0, stated: r.statedMore ?? 0 })
          setError('')
        },
        (e: unknown) => !signal?.aborted && setError(errorText(e, t('settings.voclean.list.loadFailed'))),
      ),
    [t, limit],
  )
  usePolling(load, VOCLEAN_TRACKS_POLL_MS, { key: limit })
  const groups = useMemo(() => groupByReason(tracks ?? []), [tracks])

  const run = async (key: string, call: () => Promise<string>) => {
    setBusy(key)
    setProblem('')
    setDone('')
    try {
      setDone(await call())
    } catch (e) {
      setProblem(errorText(e, t('settings.voclean.list.retryFailed')))
    } finally {
      await load()
      setBusy('')
    }
  }
  const retry = (tr: VocleanTrack) =>
    run(`${tr.fileId}/${tr.voIndex}`, async () => {
      await retryVocleanTrack(tr.fileId, tr.voIndex)
      return t('settings.voclean.list.retried', { count: 1 })
    })
  const retryAll = () =>
    run('all', async () => {
      const r = await retryVocleanFailed()
      return t('settings.voclean.list.retried', { count: r.retried })
    })

  const titleOf = (tr: VocleanTrack) => fileTitle({ title: tr.title, show: tr.show ?? '', season: tr.season ?? 0, episode: tr.episode ?? 0 })

  /** A file with its audio tracks, and the button that sets their languages. */
  const fileRow = (tr: VocleanTrack, change: boolean) => {
    const title = titleOf(tr)
    return (
      <ListRow
        key={tr.fileId}
        label={title}
        hint={
          <>
            {(tr.audio ?? []).map((a, i) => (
              <ClampedText
                key={a.index}
                text={[t('settings.voclean.lang.track', { n: i + 1 }), trackFacts(a, t), trackLanguageName(a.lang), a.detected ? t('settings.voclean.lang.detected') : ''].filter(Boolean).join(' · ')}
                title={title}
                lines={2}
              />
            ))}
            <ClampedText text={baseName(tr.path)} title={title} lines={1} />
            {tr.undetected && <ClampedText text={t('settings.voclean.lang.undetected')} title={title} />}
          </>
        }
      >
        <Button
          size="small"
          variant="secondary"
          aria-label={t(change ? 'settings.voclean.lang.changeName' : 'settings.voclean.lang.setName', { title })}
          onClick={() => setEditing(tr)}
        >
          {t(change ? 'settings.voclean.lang.change' : 'settings.voclean.lang.set')}
        </Button>
      </ListRow>
    )
  }

  const row = (tr: VocleanTrack) => {
    if (tr.reason === 'no_language') return fileRow(tr, false)
    const title = titleOf(tr)
    const key = `${tr.fileId}/${tr.voIndex}`
    return (
      <ListRow
        key={key}
        label={title}
        hint={
          <>
            {trackLine(tr, t)}
            <ClampedText text={tr.external ? baseName(tr.external) : baseName(tr.path)} title={title} lines={1} />
            {tr.state === 'failed' && <ClampedText text={tr.reason === 'memory' ? waitsLine(tr, t) : triesLine(tr, t)} title={title} />}
            {(tr.reason === 'failed' || tr.reason === 'other') &&
              (tr.detail ? <ClampedText text={tr.detail} title={title} mono /> : tr.reason === 'failed' && <ClampedText text={t('settings.voclean.list.noError')} title={title} />)}
          </>
        }
      >
        {tr.state === 'failed' && (
          <Button size="small" variant="secondary" loading={busy === key} disabled={busy !== ''} onClick={() => void retry(tr)}>
            {t('common.retry')}
          </Button>
        )}
      </ListRow>
    )
  }

  return (
    <section aria-labelledby="voclean-tracks-title">
      <SettingsBackLink to={BACK} label={t('settings.group.processing')} />
      <header className={m.header}>
        <h2 id="voclean-tracks-title" className={m.title}>
          {t('settings.voclean.list.title')}
        </h2>
      </header>
      {(error || problem) && <Notice tone="destructive">{problem || error}</Notice>}
      {done && (
        <p className={`${m.groupFoot} ${m.ok} ${m.footGap}`} role="status">
          {done}
        </p>
      )}
      {!tracks && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('settings.voclean.list.loading')}
        </div>
      )}
      {tracks && tracks.length === 0 && (
        <EmptyState
          as="h3"
          role="status"
          icon={<Icon name="check" size={40} strokeWidth={1.4} />}
          title={t('settings.voclean.list.empty')}
          hint={t('settings.voclean.list.emptyHint')}
        />
      )}
      {groups.map((g) => (
        <GroupedSection
          key={g.reason}
          id={`voclean-reason-${g.reason}`}
          title={t('settings.voclean.list.group', { title: t(reasonKey(g.reason)), count: g.tracks.length + (g.reason === 'no_language' ? more.waiting : 0) })}
          footer={t(`settings.voclean.reason.${g.reason}.hint` as Key)}
          action={
            g.reason === 'failed' && g.tracks.length > 1 ? (
              <Button variant="link" disabled={busy !== ''} loading={busy === 'all'} onClick={() => void retryAll()}>
                {t('settings.voclean.list.retryAll')}
              </Button>
            ) : undefined
          }
        >
          {g.tracks.map(row)}
        </GroupedSection>
      ))}
      {stated.length > 0 && (
        <GroupedSection id="voclean-stated" title={t('settings.voclean.lang.stated')} footer={t('settings.voclean.lang.stated.hint')}>
          {stated.map((tr) => fileRow(tr, true))}
        </GroupedSection>
      )}
      {(more.waiting > 0 || more.stated > 0) && (
        <Button variant="secondary" onClick={() => setLimit(limit + VOCLEAN_TRACKS_PAGE)}>
          {t('settings.voclean.lang.more')}
        </Button>
      )}
      {editing && (
        <TrackLanguages
          file={editing}
          title={titleOf(editing)}
          onClose={() => setEditing(null)}
          onStale={(why) => {
            setEditing(null)
            setDone('')
            setProblem(why)
            void load()
          }}
          onSaved={(files) => {
            setEditing(null)
            setProblem('')
            setDone(t('settings.voclean.lang.saved', { count: files }))
            void load()
          }}
        />
      )}
    </section>
  )
}
