// «Экранное время» on a player's picture (the film player, a live channel):
// the toast before the end and the friendly stop at it (useScreenGuard).
import { Icon } from '../components/Icon'
import { useT } from '../i18n'
import type { ScreenGuard } from '../state/screenTime'
import { Button } from '../ui/Button'
import styles from './VideoPlayer.module.css'

export function ScreenStop({ guard, onClose }: { guard: ScreenGuard; onClose: () => void }) {
  const t = useT()
  return (
    <>
      {guard.warnMinutes !== null && !guard.over && (
        <div className={`${styles.screenToast} glass-strong`} role="status">
          <Icon name="clock" size={18} />
          <span>{t('player.screen.warn', { count: guard.warnMinutes })}</span>
        </div>
      )}

      {guard.over && (
        <div className={styles.errorWrap}>
          <div className={`${styles.error} ${styles.screenOver} glass-strong`} role="alert">
            <Icon name="moon" size={36} strokeWidth={1.6} />
            <h2>{t('player.screen.overTitle')}</h2>
            <p>{guard.over}</p>
            <div className={styles.errorActions}>
              <Button onClick={onClose}>{t('common.close')}</Button>
            </div>
          </div>
        </div>
      )}
    </>
  )
}
