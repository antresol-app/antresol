// An address the app has no page for, also under a section («/music/…») and
// under an addon that has no such page (`text` says that).
import { useEffect } from 'react'
import { APP_NAME } from '../brand'
import { Icon } from '../components/Icon'
import { useT } from '../i18n'
import { ButtonLink } from '../ui/Button'
import { EmptyState } from '../ui/EmptyState'
import styles from './NotFound.module.css'

export function NotFound({ text }: { text?: string }) {
  const t = useT()
  const title = t('app.notFound.title')
  useEffect(() => {
    document.title = `${title} — ${APP_NAME}`
  }, [title])
  return (
    <div className={styles.page}>
      <EmptyState
        as="h1"
        icon={<Icon name="info" size={44} strokeWidth={1.4} />}
        title={title}
        hint={text ?? t('app.notFound.text')}
        actions={<ButtonLink to="/">{t('app.notFound.home')}</ButtonLink>}
      />
    </div>
  )
}
