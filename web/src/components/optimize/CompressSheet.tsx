// «Сжать…»: one title, a few picked ones, the files of an item page, or (with
// scope.library) «Проверить медиатеку». It asks the server what the choice
// would save (the estimate, again after every change), says what it leaves
// out and why, and queues the files. The choice is for the kind of file the
// scope holds: video (resolution, HEVC, quality) or music (the MP3 bitrate);
// a pick of both kinds sets the video's, and the music follows the server's
// settings. The library pass has no choice of its own: the settings' rules
// apply. A queue is "ahead of the schedule" only when asked («Начать сейчас»).
import { useEffect, useState } from 'react'
import { errorText } from '../../api/client'
import {
  enqueueOptimize,
  estimateOptimize,
  type OptimizeEstimate,
  type OptimizeMP3,
  type OptimizeParams,
  type OptimizeQuality,
  type OptimizeScope,
} from '../../api/optimize'
import { useT, type Key } from '../../i18n'
import { reasonText } from './format'
import { formatSize } from '../../state/format'
import { Checkbox } from '../../ui/Checkbox'
import { Select } from '../../ui/Select'
import { Sheet } from '../../ui/Sheet'
import styles from './CompressSheet.module.css'

export type OptimizeKind = 'video' | 'audio'

export const HEIGHTS = [0, 2160, 1440, 1080, 720]
export const QUALITIES: OptimizeQuality[] = ['high', 'balanced', 'compact']
export const MP3S: OptimizeMP3[] = ['320', 'v0', '256']

export interface CompressSheetProps {
  scope: OptimizeScope
  /** The kinds of file the scope holds (none for the whole library). */
  kinds?: OptimizeKind[]
  /** One title's name. */
  title?: string
  /** How many are picked, when more than one: titles for a scope of itemIds, files for fileIds. */
  count?: number
  onClose: () => void
  /** How many files went to the queue. */
  onQueued: (n: number) => void
}

/** The skipped files as «Уже соответствует настройкам — 3, Файла нет на диске — 1». */
function skippedList(skipped: Record<string, number>, t: ReturnType<typeof useT>): string {
  return Object.entries(skipped)
    .filter(([, n]) => n > 0)
    .map(([code, n]) => `${reasonText(code, t)} — ${n}`)
    .join(', ')
}

export function CompressSheet({ scope, kinds = [], title, count = 1, onClose, onQueued }: CompressSheetProps) {
  const t = useT()
  const library = Boolean(scope.library)
  const video = kinds.includes('video')
  const audio = kinds.includes('audio')
  // a hand pick starts from HEVC: that is what people open the sheet for
  const [maxHeight, setMaxHeight] = useState(0)
  const [hevc, setHevc] = useState(true)
  const [quality, setQuality] = useState<OptimizeQuality>('balanced')
  const [mp3, setMp3] = useState<OptimizeMP3>('320')
  const [now, setNow] = useState(false)
  const [est, setEst] = useState<OptimizeEstimate | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const params: OptimizeParams | undefined = library
    ? undefined
    : video
      ? { kind: 'video', maxHeight, hevc, quality, mp3: '' }
      : audio
        ? { kind: 'audio', maxHeight: 0, hevc: false, quality: '', mp3 }
        : undefined

  const key = JSON.stringify([scope, params])
  useEffect(() => {
    const ac = new AbortController()
    setEst(null)
    setError('')
    estimateOptimize({ scope, params }, ac.signal).then(
      (e) => setEst(e),
      (e: unknown) => !ac.signal.aborted && setError(errorText(e, t('optimize.sheet.estimateFailed'))),
    )
    return () => ac.abort()
    // the request is its scope and params; `key` is their value
  }, [key, t])

  const go = async () => {
    setBusy(true)
    try {
      const r = await enqueueOptimize({ scope, params, now })
      onQueued(r.queued)
      onClose()
    } catch (e) {
      setError(errorText(e, t('optimize.sheet.failed')))
      setBusy(false)
    }
  }

  const skipped = est ? skippedList(est.skipped, t) : ''
  const heading = library ? t('optimize.sheet.library') : count > 1 ? t(scope.itemIds ? 'optimize.sheet.titles' : 'optimize.sheet.titleMany', { count }) : t('optimize.sheet.title', { title: title ?? '' })

  return (
    <Sheet
      title={heading}
      role="dialog"
      size="wide"
      busy={busy}
      onCancel={onClose}
      closeButton={false}
      actions={[
        { label: t('common.cancel'), kind: 'cancel', run: onClose },
        { label: library ? t('optimize.sheet.goAll') : t('optimize.sheet.go'), kind: 'primary', disabled: !est || est.files === 0 || busy, run: () => void go() },
      ]}
    >
      <div className={styles.form}>
        {video && !library && (
          <>
            <div className={styles.row}>
              <span className={styles.label}>{t('optimize.maxHeight')}</span>
              <Select
                label={t('optimize.maxHeight')}
                placement="bottom-end"
                value={String(maxHeight)}
                options={HEIGHTS.map((h) => ({ value: String(h), label: t(`optimize.maxHeight.${h || 'none'}` as Key) }))}
                onChange={(v) => setMaxHeight(Number(v))}
              />
            </div>
            <Checkbox label={t('optimize.hevc')} checked={hevc} onChange={setHevc} />
            <div className={styles.row}>
              <span className={styles.label}>{t('optimize.quality')}</span>
              <Select
                label={t('optimize.quality')}
                placement="bottom-end"
                value={quality}
                options={QUALITIES.map((q) => ({ value: q, label: t(`optimize.quality.${q}` as Key) }))}
                onChange={setQuality}
              />
            </div>
            {audio && <p className={styles.hint}>{t('optimize.sheet.musicByRules')}</p>}
          </>
        )}
        {audio && !video && !library && (
          <div className={styles.row}>
            <span className={styles.label}>{t('optimize.mp3')}</span>
            <Select label={t('optimize.mp3')} placement="bottom-end" value={mp3} options={MP3S.map((v) => ({ value: v, label: t(`optimize.mp3.${v}` as Key) }))} onChange={setMp3} />
          </div>
        )}
        <div className={styles.estimate} role="status">
          {error ? (
            <span className={styles.error} role="alert">
              {error}
            </span>
          ) : !est ? (
            t('optimize.sheet.counting')
          ) : est.files === 0 ? (
            t('optimize.sheet.nothing')
          ) : (
            t('optimize.sheet.estimate', { count: est.files, size: formatSize(est.bytes), est: formatSize(est.estBytes) })
          )}
          {skipped && <p className={styles.hint}>{t('optimize.sheet.skipped', { list: skipped })}</p>}
        </div>
        <Checkbox label={t('optimize.sheet.now')} checked={now} onChange={setNow} />
      </div>
    </Sheet>
  )
}
