// «Внешние источники» (/tv/manage/sources, admin): the external playlists as
// a compact list — name, masked address, status, counts, new channels; a
// refresh that lost too many channels asks right under its row — each
// opening its own page (settings and channels); then the sets, the devices
// they are assigned to, and the TV settings (Xtream Codes).
import { useCallback, useEffect, useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { APP_NAME } from '../../../brand'
import { errorText, getUsers } from '../../../api/client'
import { confirmDrop, createSource, getDevices, getSets, getSources, putTvSettings, refreshSource, rejectDrop, retryCategories, type CategoryProgress, type ChannelSet, type Device, type Source } from '../../../api/iptv'
import type { User } from '../../../api/types'
import { Icon } from '../../../components/Icon'
import { LoadFailed } from '../../../components/LoadFailed'
import { locale, useT, type TFunction } from '../../../i18n'
import { ago } from '../../../state/format'
import { Badge } from '../../../ui/Badge'
import { Button, ButtonLink } from '../../../ui/Button'
import { EmptyState } from '../../../ui/EmptyState'
import { useChannelsFrame } from '../manageBase'
import { GroupedSection, ListRow } from '../../../ui/List'
import { Notice } from '../../../ui/Notice'
import { Toast } from '../../../ui/Toast'
import { Toggle } from '../../../ui/Toggle'
import { DevicesPanel, SetsPanel } from './SetsDevices'
import { SourceEditor } from './SourceEditor'
import styles from './Sources.module.css'

export const num = (n: number) => n.toLocaleString(locale())

/** «Обновлён 3 ч назад» / «Ещё не обновлялся». */
export const refreshedText = (t: TFunction, s: Source) => (s.lastOk ? t('iptv.refreshed', { ago: ago(s.lastOk) }) : t('iptv.refreshedNever'))

/** Where a source comes from, without its secrets. */
export const sourceAddress = (s: Source) => (s.kind === 'xtream' && s.xtream ? `${s.xtream.server} · ${s.xtream.user}` : s.url)

/** The answer of a refresh, in a line. */
export function refreshSummary(t: TFunction, r: { ok: boolean; error?: string; result: { total: number; new: number; lost: number; pendingDrop: number } }) {
  if (!r.ok) return t('iptv.refreshFailed', { error: r.error ?? '' })
  if (r.result.pendingDrop) return t('iptv.drop.title', { lost: num(r.result.pendingDrop), total: num(r.result.total + r.result.pendingDrop) })
  return t('iptv.refreshDone', { total: num(r.result.total), new: num(r.result.new), lost: num(r.result.lost) })
}

/** The pending-drop notice: «Подтвердить» (destructive) takes the shorter list, the other keeps the old one. */
export function DropNotice({ s, busy, onConfirm, onKeep, as }: { s: Source; busy?: string; onConfirm: () => void; onKeep: () => void; as?: 'li' | 'div' }) {
  const t = useT()
  const total = s.counts.total
  return (
    <Notice
      as={as}
      title={t('iptv.drop.title', { lost: num(s.pendingDrop), total: num(total) })}
      actions={
        <>
          <Button variant="secondary" size="small" loading={busy === 'keep'} disabled={!!busy} onClick={onKeep}>
            {t('iptv.drop.keep')}
          </Button>
          <Button variant="destructive" size="small" loading={busy === 'confirm'} disabled={!!busy} onClick={onConfirm}>
            {t('iptv.drop.confirm')}
          </Button>
        </>
      }
    >
      {t('iptv.drop.message')}
    </Notice>
  )
}

export function SourcesPage() {
  const t = useT()
  const navigate = useNavigate()
  const frame = useChannelsFrame()
  const Title = frame.embedded ? 'h2' : 'h1'
  const [sources, setSources] = useState<Source[] | null>(null)
  const [xtream, setXtream] = useState(false)
  const [categories, setCategories] = useState<CategoryProgress | null>(null)
  const [sets, setSets] = useState<ChannelSet[]>([])
  const [devices, setDevices] = useState<Device[]>([])
  const [users, setUsers] = useState<User[]>([])
  const [error, setError] = useState('')
  const [busy, setBusy] = useState<Record<number, string>>({})
  const [adding, setAdding] = useState(false)
  const [toast, setToast] = useState('')

  useEffect(() => {
    document.title = `${t('iptv.title')} — ${APP_NAME}`
  }, [t])
  const load = useCallback(() => {
    getSources().then(
      (r) => {
        setSources(r.sources)
        setXtream(r.xtreamEnabled)
        setCategories(r.categories ?? null)
        setError('')
      },
      (e: unknown) => setError(errorText(e, t('iptv.loadFailed'))),
    )
    getSets().then(setSets, () => undefined)
    getDevices().then(setDevices, () => undefined)
    getUsers().then(setUsers, () => undefined)
  }, [t])
  useEffect(load, [load])
  // while a round runs, the line follows it
  useEffect(() => {
    if (!categories?.running) return
    const id = window.setTimeout(() => {
      getSources().then(
        (r) => setCategories(r.categories ?? null),
        () => setCategories((c) => c && { ...c }),
      )
    }, 3000)
    return () => window.clearTimeout(id)
  }, [categories])
  useEffect(() => {
    if (!toast) return
    const id = window.setTimeout(() => setToast(''), 4000)
    return () => window.clearTimeout(id)
  }, [toast])

  const retry = () => {
    retryCategories().then(
      (r) => setCategories(r.categories),
      (e: unknown) => setToast(errorText(e, t('common.genericError'))),
    )
  }
  const replace = (s: Source) => setSources((list) => list?.map((x) => (x.id === s.id ? s : x)) ?? null)
  const drop = (s: Source, what: 'confirm' | 'keep') => {
    setBusy((b) => ({ ...b, [s.id]: what }))
    const done = () => setBusy(({ [s.id]: _, ...b }) => b)
    const call = what === 'confirm' ? confirmDrop(s.id).then((r) => r.source) : rejectDrop(s.id)
    call.then(
      (next) => {
        replace(next)
        setToast(what === 'confirm' ? t('iptv.drop.confirmed') : t('iptv.drop.kept'))
        done()
      },
      (e: unknown) => {
        setToast(errorText(e, t('common.genericError')))
        done()
      },
    )
  }

  return (
    <div className={frame.page(styles.page)}>
      <div className={frame.column(styles.column)}>
        <ButtonLink to={frame.base} variant="plain" size="small" icon="chevronLeft" className={styles.back}>
          {t('iptv.back')}
        </ButtonLink>
        <header className={frame.header(styles.header)}>
          <Title className={frame.title(styles.title)}>{t('iptv.title')}</Title>
          <Button icon="plus" onClick={() => setAdding(true)}>
            {t('iptv.add')}
          </Button>
        </header>

        {error && (
          <LoadFailed title={t('common.loadFailed')} message={error} retry={t('common.retry')} onRetry={load} />
        )}
        {sources && sources.length === 0 && (
          <EmptyState icon={<Icon name="broadcast" size={44} strokeWidth={1.4} />} title={t('iptv.emptyTitle')} hint={t('iptv.emptyHint')} />
        )}
        {sources && sources.length > 0 && (
          <GroupedSection title={t('iptv.sources')} footer={categories && categories.done < categories.total ? <CategoriesLine c={categories} onRetry={retry} /> : undefined}>
            {sources.map((s) => (
              <SourceRow key={s.id} s={s} busy={busy[s.id]} onConfirm={() => drop(s, 'confirm')} onKeep={() => drop(s, 'keep')} />
            ))}
          </GroupedSection>
        )}

        {sources && (
          <>
            <SetsPanel sets={sets} sources={sources} onSets={setSets} onToast={setToast} />
            <DevicesPanel sets={sets} devices={devices} users={users} onDevices={setDevices} onReload={() => getDevices().then(setDevices, () => undefined)} onToast={setToast} />
            <GroupedSection title={t('iptv.settings')}>
              <ListRow label={t('iptv.xtream')}>
                <Toggle
                  label={t('iptv.xtream')}
                  checked={xtream}
                  onChange={(on) => {
                    setXtream(on)
                    putTvSettings({ xtreamEnabled: on }).catch((e: unknown) => {
                      setXtream(!on)
                      setToast(errorText(e, t('common.genericError')))
                    })
                  }}
                />
              </ListRow>
            </GroupedSection>
          </>
        )}
      </div>

      {adding && (
        <SourceEditor
          source={null}
          xtreamEnabled={xtream}
          users={users}
          onClose={() => setAdding(false)}
          onSave={async (body) => {
            const s = await createSource(body)
            setAdding(false)
            const r = await refreshSource(s.id).catch(() => null)
            if (r) setToast(refreshSummary(t, r))
            navigate(`${frame.base}/sources/${s.id}`)
          }}
        />
      )}
      {toast && <Toast>{toast}</Toast>}
    </div>
  )
}

const STOPPED = {
  answer: 'iptv.cats.answer',
  noAnswer: 'iptv.cats.noAnswer',
  limit: 'iptv.cats.limit',
  key: 'iptv.cats.key',
  unavailable: 'iptv.cats.unavailable',
} as const

/** «Категории: 240 из 3 388», why they stopped and «Повторить». */
function CategoriesLine({ c, onRetry }: { c: CategoryProgress; onRetry: () => void }) {
  const t = useT()
  const why = c.stopped ? t(STOPPED[c.stopped]) : c.aside > 0 && !c.running ? t('iptv.cats.aside', { count: c.aside }) : ''
  return (
    <>
      <span>{[t('iptv.cats.progress', { done: num(c.done), total: num(c.total) }), why].filter(Boolean).join(' · ')}</span>
      {why && (
        <>
          {' '}
          <Button variant="link" onClick={onRetry}>
            {t('common.retry')}
          </Button>
        </>
      )}
    </>
  )
}

function SourceRow({ s, busy, onConfirm, onKeep }: { s: Source; busy?: string; onConfirm: () => void; onKeep: () => void }) {
  const t = useT()
  const frame = useChannelsFrame()
  const c = s.counts
  return (
    <>
      <ListRow
        className={styles.linkRow}
        leading={
          <span className={styles.glyph}>
            <Icon name="broadcast" size={18} />
          </span>
        }
        label={
          <span className={styles.nameLine}>
            <Link to={`${frame.base}/sources/${s.id}`} className={styles.rowLink}>
              {s.name}
            </Link>
            {c.new > 0 && (
              <Badge tone="accent" round>
                {t('iptv.newCount', { count: c.new })}
              </Badge>
            )}
          </span>
        }
        status={s.lastError ? <span className={styles.error}>{t('iptv.lastError', { error: s.lastError })}</span> : undefined}
      >
        <Icon name="chevronRight" size={16} className={styles.chevron} />
      </ListRow>
      {s.pendingDrop > 0 && <DropNotice as="li" s={s} busy={busy} onConfirm={onConfirm} onKeep={onKeep} />}
    </>
  )
}
