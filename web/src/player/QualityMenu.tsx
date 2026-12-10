// «Качество»: Авто / Оригинал / 1080p / 720p / 480p. «Авто» is the original at
// home and «Качество вне дома» (Настройки) outside it. A choice restarts the
// video at the same place. With «Экономия трафика» (player/dataSaver) on, the
// menu says so and offers only 480p: whatever was chosen is asked for at 480p.
import type { Quality, QualityInfo, StreamQualityInfo } from '../api/types'
import { MenuHeading, MenuItem, Menu } from '../ui/Menu'
import { t, useT } from '../i18n'
import { DATA_SAVER_QUALITY, effectiveQuality, useDataSaver } from './dataSaver'
import styles from './QualityMenu.module.css'

// labels are getters: read at render time in the interface language
export const QUALITIES: { value: Quality; readonly label: string }[] = [
  { value: 'auto', get label() { return t('common.auto') } },
  { value: 'original', get label() { return t('common.original') } },
  { value: '1080', label: '1080p' },
  { value: '720', label: '720p' },
  { value: '480', label: '480p' },
]

const QUALITY_KEY = 'vault.player.quality'

/** The quality chosen last on this device («Авто» by default): films and channels share it. */
export function savedQuality(): Quality {
  let q: string | null = null
  try {
    q = localStorage.getItem(QUALITY_KEY)
  } catch {
    /* storage blocked */
  }
  return QUALITIES.some((x) => x.value === q) ? (q as Quality) : 'auto'
}

/** Keeps the quality chosen for the next film or channel on this device. */
export function saveQuality(q: Quality) {
  try {
    localStorage.setItem(QUALITY_KEY, q)
  } catch {
    /* private mode */
  }
}

const label = (q: Quality) => QUALITIES.find((x) => x.value === q)?.label ?? t('common.auto')

/** What «Авто» means right now, in plain words. */
export function autoDetail(info: QualityInfo | null, live = false): string {
  if (!info) return t('player.quality.picking')
  if (info.applied === 'original') {
    // a channel is always encoded: its «original» is its full stream, not the file
    if (live) return info.remote ? t('player.quality.liveFull') : t('player.quality.homeLiveFull')
    return info.remote ? t('player.quality.asInFile') : t('player.quality.homeAsInFile')
  }
  return t('player.quality.away', { label: label(info.applied) })
}

export interface QualityMenuProps {
  quality: Quality
  info: QualityInfo | null
  onChange: (q: Quality) => void
  onOpenChange?: (open: boolean) => void
  /** A channel: «Оригинал» is the channel's full stream (always encoded), not the file. */
  live?: boolean
}

export function QualityMenu({ quality, info, onChange, onOpenChange, live = false }: QualityMenuProps) {
  const t = useT()
  const saver = useDataSaver()
  // the saver plays everything at 480p: that is the choice shown and checked
  const current = effectiveQuality(quality, saver)
  const shown = quality === 'auto' && !saver && info && info.applied !== 'original' ? t('player.quality.autoApplied', { label: label(info.applied) }) : label(current)
  return (
    <Menu
      label={t('common.quality')}
      placement="top-end"
      className={styles.menu}
      onOpenChange={onOpenChange}
      trigger={(p) => (
        <button {...p} type="button" className={styles.trigger} aria-label={t('player.quality.aria', { shown })} title={t('common.quality')}>
          <span className={styles.pill}>{shown}</span>
        </button>
      )}
    >
      {(close) => (
        <div role="group" aria-label={t('common.quality')}>
          <MenuHeading>{t('common.quality')}</MenuHeading>
          {saver && <MenuHeading>{t('player.quality.dataSaver', { label: label(DATA_SAVER_QUALITY) })}</MenuHeading>}
          {QUALITIES.map((q) => (
            <MenuItem
              key={q.value}
              label={q.label}
              // the saver caps what «Авто» and «Оригинал» mean: their details would be wrong
              detail={saver ? undefined : q.value === 'auto' ? autoDetail(info, live) : q.value === 'original' ? t(live ? 'player.quality.liveFullDetail' : 'player.quality.originalDetail') : undefined}
              checked={q.value === current}
              disabled={saver && q.value !== DATA_SAVER_QUALITY}
              onSelect={() => {
                close()
                if (q.value !== current) onChange(q.value)
              }}
            />
          ))}
        </div>
      )}
    </Menu>
  )
}

export interface StreamQualityMenuProps {
  /** The source's qualities («1080p», «720p»…) and the one playing. */
  info: StreamQualityInfo
  onChange: (q: string) => void
  onOpenChange?: (open: boolean) => void
}

/** «Качество» of a stream: the qualities its source offers; a choice plays it again at the same place. */
export function StreamQualityMenu({ info, onChange, onOpenChange }: StreamQualityMenuProps) {
  if (info.options.length === 0) return null
  const t = useT()
  const shown = info.current || info.options[0]!
  return (
    <Menu
      label={t('common.quality')}
      placement="top-end"
      className={styles.menu}
      onOpenChange={onOpenChange}
      trigger={(p) => (
        <button {...p} type="button" className={styles.trigger} aria-label={t('player.quality.aria', { shown })} title={t('common.quality')}>
          <span className={styles.pill}>{shown}</span>
        </button>
      )}
    >
      {(close) => (
        <div role="group" aria-label={t('common.quality')}>
          <MenuHeading>{t('common.quality')}</MenuHeading>
          {info.options.map((q) => (
            <MenuItem
              key={q}
              label={q}
              checked={q === shown}
              onSelect={() => {
                close()
                if (q !== shown) onChange(q)
              }}
            />
          ))}
        </div>
      )}
    </Menu>
  )
}
