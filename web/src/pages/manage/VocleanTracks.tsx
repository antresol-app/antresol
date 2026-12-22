// «Настройки сервера → Обработка → Очищенные озвучки → Неподходящие дорожки»:
// the voice-overs the server did not clean, grouped by why — the failed ones
// first (each with its error cut to two lines, the rest behind «Подробнее»,
// and «Повторить»; «Повторить все» on the group), then the not eligible ones
// by reason, the most common first, with a footnote only where something can be
// done about it. A row: the film or «Сериал · S2E6 · Серия» and the studio. A
// file whose tracks say no language has «Указать язык» (TrackLanguages.tsx,
// which lists them); the files
// with a language set by hand or heard by the server come last, to
// put right or take back.
// Its own endpoint (/api/admin/voclean/tracks).
import { useCallback, useEffect, useMemo, useState } from 'react'
import { APP_NAME } from '../../brand'
import { errorText, getVocleanTracks, retryVocleanFailed, retryVocleanTrack } from '../../api/client'
import type { VocleanReason, VocleanTrack } from '../../api/types'
import { Icon } from '../../components/Icon'
import { fileTitle } from '../../components/optimize/fileText'
import { useT, type Key } from '../../i18n'
import { usePolling } from '../../state/usePolling'
import { Button } from '../../ui/Button'
import { ClampedText } from '../../ui/ClampedText'
import { EmptyState } from '../../ui/EmptyState'
import { GroupedSection, ListRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Spinner } from '../../ui/Spinner'
import { SettingsBackLink } from './Manage'
import m from './Manage.module.css'
import { TrackLanguages } from './TrackLanguages'

/** Where this page lives, and where its back link leads. */
export const VOCLEAN_TRACKS_PATH = '/manage/settings/processing/voclean'
const BACK = '/manage/settings/processing/cleaning'

/** How often the list is read again while the page is open (a pass may move tracks). */
export const VOCLEAN_TRACKS_POLL_MS = 15_000
/** How many files waiting for a language (and set by hand) one «Показать ещё» adds. */
export const VOCLEAN_TRACKS_PAGE = 200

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

/** The reasons a person can do something about: what, in one sentence under the group. */
const HINTED: VocleanReason[] = ['stereo', 'interleaved', 'memory']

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
            {tr.studio || tr.trackTitle}
            {(tr.reason === 'failed' || tr.reason === 'other') && tr.detail && <ClampedText text={tr.detail} title={title} mono />}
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
      <SettingsBackLink to={BACK} label={t('settings.voclean.group')} />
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
        />
      )}
      {groups.map((g) => (
        <GroupedSection
          key={g.reason}
          id={`voclean-reason-${g.reason}`}
          title={t('settings.voclean.list.group', { title: t(reasonKey(g.reason)), count: g.tracks.length + (g.reason === 'no_language' ? more.waiting : 0) })}
          footer={HINTED.includes(g.reason) ? t(`settings.voclean.reason.${g.reason}.hint` as Key) : undefined}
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
        <GroupedSection id="voclean-stated" title={t('settings.voclean.lang.stated')}>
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
