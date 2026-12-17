// «Хранилище» like macOS: one bar with a coloured segment per category and
// «Свободно N ГБ из M». A click shows the legend with sizes.
import { useEffect, useState } from 'react'
import { getUsage } from '../../api/files'
import type { FileUsage } from '../../api/types'
import { segmentsOf, UsageBar, withCounting } from '../../components/DiskMeter'
import { Menu } from '../../ui/Menu'
import { formatSize } from './model'
import styles from './StorageBar.module.css'
import { useT } from '../../i18n'

let cached: { at: number; usage: FileUsage } | null = null
/** How often a pending usage report (its categories still being counted) is asked again. */
export const USAGE_POLL_MS = 3000
/** For tests. */
export const resetUsageCache = () => {
  cached = null
}

function useUsage(refresh: number) {
  const [usage, setUsage] = useState<FileUsage | null>(cached?.usage ?? null)
  const [failed, setFailed] = useState(false)
  // a pending report is asked again (and never cached)
  const [again, setAgain] = useState(0)
  useEffect(() => {
    if (cached && Date.now() - cached.at < 60_000 && refresh === 0 && again === 0) return
    const ac = new AbortController()
    let timer = 0
    getUsage(ac.signal).then(
      (u) => {
        // an answer that lands after the unmount (or a newer ask) starts no timer: nothing would clear it
        if (ac.signal.aborted) return
        cached = u.pending ? null : { at: Date.now(), usage: u }
        setUsage(u)
        setFailed(false)
        // a report without the disk (a member's) draws no bar: nothing to ask again for
        if (u.pending && u.total > 0) timer = window.setTimeout(() => setAgain((n) => n + 1), USAGE_POLL_MS)
      },
      () => {
        if (!ac.signal.aborted) setFailed(true)
      },
    )
    return () => {
      ac.abort()
      window.clearTimeout(timer)
    }
  }, [refresh, again])
  return { usage, failed }
}

export function StorageBar({ refresh = 0, large }: { refresh?: number; large?: boolean }) {
  const { usage: u, failed } = useUsage(refresh)
  const t = useT()
  if (!u || u.total <= 0) {
    if (!failed) return null
    return (
      <div className={`${styles.card} ${large ? styles.large : ''}`} role="status">
        <span className={styles.title}>{t('files.storage')}</span>
        <span className={styles.free}>{t('files.storage.failed')}</span>
      </div>
    )
  }
  const parts = withCounting(segmentsOf(u.categories), u.used, u.pending)
  const full = u.used / u.total
  const bar = <UsageBar className={styles.bar} segments={parts} total={u.total} label={t('files.storage.usedOf', { used: formatSize(u.used), total: formatSize(u.total) })} />
  const free = (
    <span className={`${styles.free} ${full >= 0.85 ? styles.warn : ''}`}>
      {full >= 0.95 ? `${t('files.storage.almostFull')} · ` : ''}
      {t('files.storage.freeOf', { free: formatSize(u.free), total: formatSize(u.total) })}
    </span>
  )
  const legend = (
    <ul className={styles.legend}>
      {parts.map((s) => (
        <li key={s.id}>
          <span className={styles.dot} style={{ background: s.color }} />
          <span className={styles.lname}>{s.label}</span>
          <span className={styles.lsize}>{formatSize(s.bytes)}</span>
        </li>
      ))}
      <li>
        <span className={`${styles.dot} ${styles.dotFree}`} />
        <span className={styles.lname}>{t('files.storage.free')}</span>
        <span className={styles.lsize}>{formatSize(u.free)}</span>
      </li>
    </ul>
  )

  if (large) {
    return (
      <section className={`${styles.card} ${styles.large}`} aria-label={t('files.storage')}>
        <div className={styles.head}>
          <span className={styles.title}>{t('files.storage')}</span>
          <span className={styles.used}>{t('files.storage.of', { used: formatSize(u.used), total: formatSize(u.total) })}</span>
        </div>
        {bar}
        {legend}
      </section>
    )
  }

  return (
    <Menu
      label={t('files.storage')}
      placement="top-start"
      className={styles.pop}
      trigger={(tp) => (
        <button {...tp} type="button" className={styles.card} aria-label={t('files.storage.details')}>
          <span className={styles.title}>{t('files.storage')}</span>
          {bar}
          {free}
        </button>
      )}
    >
      {() => (
        <div className={styles.popBody}>
          <div className={styles.head}>
            <span className={styles.title}>{t('files.storage.mediaDisk')}</span>
            <span className={styles.used}>
              {t('files.storage.of', { used: formatSize(u.used), total: formatSize(u.total) })}
            </span>
          </div>
          {bar}
          {legend}
        </div>
      )}
    </Menu>
  )
}
