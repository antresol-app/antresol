// «Мои запросы» (a kid profile, from the profile menu): what this profile
// asked for and what the parents answered — «Ждёт ответа», «Одобрено —
// скоро появится», «Уже в медиатеке» (a link to it), «Родитель отказал» with
// the reason. Updates live (request.changed, library.updated). Opening it
// leaves the answers off the number on the app icon.
import { useEffect } from 'react'
import { markTopicSeen } from '../api/client'
import { APP_NAME } from '../brand'
import { RequestStatus } from '../components/RequestButton'
import { Icon } from '../components/Icon'
import { ago } from '../state/format'
import { useMyRequests } from '../state/kidRequests'
import { useSession } from '../state/session'
import { useT } from '../i18n'
import { RequestCard } from './RequestCard'
import { EmptyState } from '../ui/EmptyState'
import m from './manage/Manage.module.css'
import s from './Search.module.css'

export function MyRequests() {
  const t = useT()
  const { user } = useSession()
  const { requests } = useMyRequests(user?.id ?? 0)
  const list = [...requests.values()].sort((a, b) => b.createdAt.localeCompare(a.createdAt) || b.id - a.id)
  useEffect(() => {
    document.title = `${t('requests.mine')} — ${APP_NAME}`
  }, [t])
  // what the page shows is seen: the server is told once per opening, and
  // what it answers is of no interest to the page
  useEffect(() => {
    markTopicSeen('requests').catch(() => {})
  }, [])

  return (
    <div className={m.page}>
      <div className={m.requests}>
        <header className={m.header}>
          <h1 className={m.title}>{t('requests.mine')}</h1>
        </header>
        {list.length === 0 ? (
          <EmptyState icon={<Icon name="send" size={40} strokeWidth={1.4} />} title={t('requests.mineEmpty')} />
        ) : (
          <ul className={s.candidates}>
            {list.map((r) => (
              <RequestCard key={r.id} request={r} line={ago(r.createdAt)}>
                <div className={s.buttons}>
                  <RequestStatus request={r} />
                </div>
              </RequestCard>
            ))}
          </ul>
        )}
      </div>
    </div>
  )
}

export default MyRequests
