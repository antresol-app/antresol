// «Настройки сервера → Обработка → Сжатие медиатеки»: what the server
// re-encodes smaller (a video to HEVC and/or a lower height, lossless music
// to MP3, the heavy audio of videos to E-AC-3 — «Звук видео») and for how long the original is kept for the undo. Every rule is
// off until switched on. «Когда сжимать»: «Сразу после загрузки» takes only the
// files added after it was turned on, as soon as nobody watches;
// «Сжимать медиатеку автоматически» checks the rest of the library once a day
// and queues what «Проверить медиатеку» (the estimate, then «Сжать всё») would;
// and the library's work goes in the shared window of the heavy tasks
// («Тяжёлые задачи», HeavyWindowSettings.tsx), at any time nobody watches, or in
// hours of its own (the same editor). A change saves at once
// (/api/settings/optimize, its own endpoint). The jobs and their undo are on
// «История» (pages/manage/OptimizeHistory.tsx).
import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { errorText } from '../../api/client'
import { getOptimize, saveOptimize, type OptimizeMP3, type OptimizePace, type OptimizeQuality, type OptimizeSettings, type OptimizeTracks, type OptimizeView } from '../../api/optimize'
import { totalsLine } from '../../components/optimize/format'
import { CompressSheet, HEIGHTS, MP3S, QUALITIES } from '../../components/optimize/CompressSheet'
import { savable, ScheduleWindowsEditor } from '../../components/schedule/ScheduleWindowsEditor'
import { useT, type Key } from '../../i18n'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../../ui/List'
import { Select } from '../../ui/Select'
import { Spinner } from '../../ui/Spinner'
import { Toggle } from '../../ui/Toggle'
import m from './Manage.module.css'

const KEEP_DAYS = [0, 1, 3, 7, 14, 30]
const MIN_SAVINGS = [10, 15, 25]
const FLOORS = [5, 10, 20]
const TRACKS: OptimizeTracks[] = ['all', 'ru_orig']
const PACES: OptimizePace[] = ['background', 'normal', 'fast']
const PARALLEL = [2, 3, 4]
/** A list of numbers with the saved value among them (a value set through the API is shown, not lost). */
const withCurrent = (list: number[], v: number) => (list.includes(v) ? list : [...list, v].sort((a, b) => a - b))

/** `title`: the group's heading (the section is one part of «Обработка»). */
export function OptimizeSection({ title }: { title?: string } = {}) {
  const t = useT()
  const navigate = useNavigate()
  const [view, setView] = useState<OptimizeView | null>(null)
  const [error, setError] = useState('')
  const [checking, setChecking] = useState(false)
  // what «Сжать всё» queued
  const [note, setNote] = useState('')
  // the settings as the last change left them: a quick second change builds on it, not on a stale render
  const latest = useRef<OptimizeSettings | null>(null)
  // the hours as the editor has them: a window still without a day is not saved, and stays on screen through the other changes
  const [editedWhen, setEditedWhen] = useState<OptimizeSettings['when'] | null>(null)

  useEffect(() => {
    const ac = new AbortController()
    getOptimize(ac.signal).then(
      (v) => {
        // an answer that is not the settings (a proxy's page) is no settings
        if (!v?.settings?.video) return setError(t('optimize.loadFailed'))
        latest.current = v.settings
        setView(v)
      },
      (e: unknown) => !ac.signal.aborted && setError(errorText(e, t('optimize.loadFailed'))),
    )
    return () => ac.abort()
  }, [t])

  const change = (patch: Partial<OptimizeSettings>) => {
    const base = latest.current
    if (!base) return
    const next = { ...base, ...patch }
    latest.current = next
    setView((v) => v && { ...v, settings: next })
    saveOptimize(next).then(
      () => setError(''),
      (e: unknown) => {
        setError(errorText(e, t('optimize.saveFailed')))
        // what the server holds is what the rows show
        getOptimize().then(
          (v) => {
            latest.current = v.settings
            setEditedWhen(null)
            setView(v)
          },
          () => undefined,
        )
      },
    )
  }

  if (!view) {
    return (
      <GroupedSection title={title}>
        <ListRow label={t('optimize.group')}>
          {error ? (
            <span className={m.problem} role="alert">
              {error}
            </span>
          ) : (
            <span className={m.spinnerRow} role="status">
              <Spinner track className={m.spinner} />
            </span>
          )}
        </ListRow>
      </GroupedSection>
    )
  }

  const s = view.settings
  // a server from before the audio rule sends none: it is off
  const audio = s.audio ?? { slim: false, tracks: 'all' }

  return (
    <>
      <GroupedSection
        title={title}
        footer={
          <>
            {t('optimize.encoder', { name: t(`optimize.encoder.${view.encoder}` as Key) })}
            <br />
            {t('optimize.redo.hint')}
          </>
        }
      >
        {error && <ListRow label={t('optimize.group')} status={<span className={m.problem}>{error}</span>} />}
        <ListRow label={t('optimize.maxHeight')}>
          <Select
            label={t('optimize.maxHeight')}
            placement="bottom-end"
            value={String(s.video.maxHeight)}
            options={HEIGHTS.map((h) => ({ value: String(h), label: t(`optimize.maxHeight.${h || 'none'}` as Key) }))}
            onChange={(v) => change({ video: { ...s.video, maxHeight: Number(v) } })}
          />
        </ListRow>
        <ListRow label={t('optimize.hevc')}>
          <Toggle label={t('optimize.hevc')} checked={s.video.hevc} onChange={(hevc) => change({ video: { ...s.video, hevc } })} />
        </ListRow>
        <ListRow label={t('optimize.quality')} hint={QUALITIES.includes(s.video.quality) ? t(`optimize.quality.${s.video.quality}.hint` as Key) : undefined}>
          <Select
            label={t('optimize.quality')}
            placement="bottom-end"
            value={s.video.quality}
            options={QUALITIES.map((q) => ({ value: q, label: t(`optimize.quality.${q}` as Key) }))}
            onChange={(quality: OptimizeQuality) => change({ video: { ...s.video, quality } })}
          />
        </ListRow>
        <ListRow label={t('optimize.lossless')}>
          <Toggle label={t('optimize.lossless')} checked={s.music.lossless} onChange={(lossless) => change({ music: { ...s.music, lossless } })} />
        </ListRow>
        {s.music.lossless && (
          <ListRow label={t('optimize.mp3')}>
            <Select
              label={t('optimize.mp3')}
              placement="bottom-end"
              value={s.music.mp3}
              options={MP3S.map((v) => ({ value: v, label: t(`optimize.mp3.${v}` as Key) }))}
              onChange={(mp3: OptimizeMP3) => change({ music: { ...s.music, mp3 } })}
            />
          </ListRow>
        )}
        <ListRow label={t('optimize.keep')}>
          <Select
            label={t('optimize.keep')}
            placement="bottom-end"
            value={String(s.keepDays)}
            options={withCurrent(KEEP_DAYS, s.keepDays).map((d) => ({ value: String(d), label: d === 0 ? t('optimize.keep.none') : t('optimize.keep.days', { count: d }) }))}
            onChange={(v) => change({ keepDays: Number(v) })}
          />
        </ListRow>
        <ListRow label={t('optimize.minSaving')}>
          <Select
            label={t('optimize.minSaving')}
            placement="bottom-end"
            value={String(s.minSavingPct)}
            options={withCurrent(MIN_SAVINGS, s.minSavingPct).map((n) => ({ value: String(n), label: t('optimize.percent', { n }) }))}
            onChange={(v) => change({ minSavingPct: Number(v) })}
          />
        </ListRow>
        <ListRow label={t('optimize.freeFloor')}>
          <Select
            label={t('optimize.freeFloor')}
            placement="bottom-end"
            value={String(s.freeFloorPct)}
            options={withCurrent(FLOORS, s.freeFloorPct).map((n) => ({ value: String(n), label: t('optimize.percentOfDisk', { n }) }))}
            onChange={(v) => change({ freeFloorPct: Number(v) })}
          />
        </ListRow>
        <ListRow label={totalsLine(view.totals, t)} status={note || undefined} />
        <ListSelectRow tone="accent" label={t('optimize.check')} onSelect={() => setChecking(true)} />
        <ListLinkRow label={t('optimize.suggest')} onOpen={() => navigate('/manage/processing/compression')} />
        <ListLinkRow label={t('optimize.history')} onOpen={() => navigate('/manage/processing/compression/history')} />
        {checking && <CompressSheet scope={{ library: true }} onClose={() => setChecking(false)} onQueued={(n) => setNote(t(n > 0 ? 'optimize.queued' : 'optimize.queued.none', { count: n }))} />}
      </GroupedSection>
      <GroupedSection title={t('optimize.audio.title')} footer={t('optimize.audio.footer')}>
        <ListRow label={t('optimize.audio.slim')}>
          <Toggle label={t('optimize.audio.slim')} checked={audio.slim} onChange={(slim) => change({ audio: { ...audio, slim } })} />
        </ListRow>
        {audio.slim && (
          <ListRow label={t('optimize.audio.tracks')} hint={audio.tracks === 'ru_orig' ? t('optimize.audio.tracks.ru_orig.hint') : undefined}>
            <Select
              label={t('optimize.audio.tracks')}
              placement="bottom-end"
              value={audio.tracks}
              options={TRACKS.map((v) => ({ value: v, label: t(`optimize.audio.tracks.${v}` as Key) }))}
              onChange={(tracks: OptimizeTracks) => change({ audio: { ...audio, tracks } })}
            />
          </ListRow>
        )}
      </GroupedSection>
      {s.pace !== undefined && (
        <GroupedSection title={t('optimize.pace.title')}>
          {PACES.map((p) => (
            <ListSelectRow key={p} label={t(`optimize.pace.${p}` as Key)} hint={t(`optimize.pace.${p}.hint` as Key)} selected={s.pace === p} onSelect={() => change({ pace: p })} />
          ))}
          {s.pace === 'fast' && (
            <ListRow label={t('optimize.pace.parallel')}>
              <Select
                label={t('optimize.pace.parallel')}
                placement="bottom-end"
                value={String(s.parallel ?? 2)}
                options={PARALLEL.map((n) => ({ value: String(n), label: String(n) }))}
                onChange={(v) => change({ parallel: Number(v) })}
              />
            </ListRow>
          )}
        </GroupedSection>
      )}
      <GroupedSection title={t('optimize.when.title')} footer={t('optimize.when.footer')}>
        <ListRow label={t('optimize.auto')} hint={t('optimize.auto.hint')}>
          <Toggle label={t('optimize.auto')} checked={s.auto} onChange={(auto) => change({ auto })} />
        </ListRow>
        <ListRow label={t('optimize.autoLibrary')} hint={t('optimize.autoLibrary.hint')}>
          <Toggle label={t('optimize.autoLibrary')} checked={s.autoLibrary} onChange={(autoLibrary) => change({ autoLibrary })} />
        </ListRow>
        <ScheduleWindowsEditor
          label={t('optimize.when')}
          value={editedWhen ?? s.when}
          zone={view}
          names={{ now: { label: t('optimize.when.now'), short: t('optimize.when.now.short') }, windows: { label: t('optimize.when.windows') } }}
          inherit={{ label: t('optimize.when.inherit'), short: t('optimize.when.inherit.short') }}
          onChange={(when) => {
            setEditedWhen(when)
            change({ when: savable(when) })
          }}
        />
      </GroupedSection>
    </>
  )
}
