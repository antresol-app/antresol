// «Уведомления»: a profile's address and what it wants to hear about by
// mail (and, where the server has a Telegram bot, in Telegram: NotifyTelegram).
// Everything is off until the profile turns it on, and no
// letter goes before the address is confirmed («Отправить проверочное
// письмо»: a code to type here, and a link in the letter). An adult opens
// it from the profile menu; a kid's are the administrator's (Профили), as
// «Звук и субтитры» are. The letters come in the interface language the
// settings were saved in. A switch saves at once, the address when the field
// is left (useAutosave); «Готово» only closes.
// «Уведомления в приложениях»: the third channel, push to the apps the profile
// has signed in to. It is there only while the profile has such a device: its
// own topics (the server names them) and the devices, each with «Удалить» —
// the profile's own list only, an administrator opening a kid's sees the
// devices and sets the topics but lets none go. A save carries the push topics
// the profile has touched, each as the screen shows it now (so a switch turned
// and turned back while a save is on its way still ends as shown), and no
// other: the rest keep following the server's defaults.
// «Сразу»: the topics someone is waiting on (an invitation to watch together,
// a kid's request, server trouble; instantTopics) come at once, to the apps and
// to the linked Telegram chat. Their switches are push's, shown apart from the
// apps' section whenever something can carry them — a device, or Telegram —
// with a line that says where they arrive.
import { useEffect, useId, useRef, useState } from 'react'
import { Link } from 'react-router'
import { PUBLIC_ADDRESS_PATH } from '../pages/manage/PublicAddressSettings'
import { confirmNotifyCode, getNotifyPrefs, removePushDevice, saveNotifyPrefs, sendNotifyVerification, unlinkTelegram, type NotifyPrefsInput, errorText } from '../api/client'
import type { NotifyPrefs, NotifyTopic, PushDevice } from '../api/types'
import { APP_NAME } from '../brand'
import { getLanguage, useT, type Key } from '../i18n'
import { useSession } from '../state/session'
import { ago } from '../state/format'
import { Button } from '../ui/Button'
import { GroupedSection, ListRow } from '../ui/List'
import { Notice } from '../ui/Notice'
import { Icon } from './Icon'
import { NotifyTelegram } from './NotifyTelegram'
import { Sheet } from '../ui/Sheet'
import { TextField } from '../ui/TextField'
import { Toggle } from '../ui/Toggle'
import { InlineError } from '../ui/InlineError'
import styles from './NotifySheet.module.css'
import { useAutosave } from './useAutosave'

export interface NotifySheetProps {
  /** Another profile's (an administrator in «Профили»); none: the signed-in one. */
  userId?: number
  /** That profile's name, for the title. */
  name?: string
  onClose: () => void
}

// The labels of the core's topics (an unknown one is not shown; the
// addons' come with their titles, addonTopics).
const topicLabel = (topic: NotifyTopic): { label: Key; hint?: Key } | null => {
  switch (topic) {
    case 'episodes':
      return { label: 'comp.notify.episodes', hint: 'comp.notify.episodesHint' }
    case 'available':
      return { label: 'comp.notify.available', hint: 'comp.notify.availableHint' }
    case 'requests':
      return { label: 'comp.notify.requests' }
  }
  return null
}

type State = { status: 'loading' } | { status: 'error'; message: string } | { status: 'ready'; prefs: NotifyPrefs }

/** «iPhone 17 · был(а) 5 мин назад»: what a device row says besides its name. */
const deviceHint = (d: PushDevice, when: (s: string) => string) => {
  // a session the server no longer sees has no time (a zero date): nothing to say
  const at = Date.parse(d.lastSeen)
  return [d.model, at > 0 ? when(ago(d.lastSeen)) : ''].filter(Boolean).join(' · ')
}

const inputOf = (p: NotifyPrefs, touched: ReadonlySet<string>): NotifyPrefsInput => ({
  email: p.email.trim(),
  episodes: p.episodes,
  available: p.available,
  requests: p.requests,
  quietHours: p.quietHours,
  lang: getLanguage(),
  emailOn: p.emailOn,
  telegramOn: p.telegramOn,
  addonTopics: p.addonTopics?.map(({ addon, topic, on }) => ({ addon, topic, on })),
  push: pushChanges(p, touched),
})

/** The push topics the profile touched, with the value they have now (absolute: a repeat is harmless); none touched: no push in the save. */
function pushChanges(p: NotifyPrefs, touched: ReadonlySet<string>): NotifyPrefsInput['push'] {
  const topics = (p.push?.topics ?? []).filter((x) => touched.has(x.topic)).map(({ topic, on }) => ({ topic, on }))
  return topics.length > 0 ? { topics } : undefined
}

/** Where the instant topics arrive, by what the profile has. */
function instantWhere(p: NotifyPrefs, ownSheet: boolean): Key {
  const devices = (p.push?.devices.length ?? 0) > 0
  const chat = Boolean(p.telegramLinked) && p.telegramOn !== false
  if (chat) return devices ? 'comp.notify.instant.appsAndTg' : 'comp.notify.instant.tg'
  if (p.telegramLinked) return devices ? 'comp.notify.instant.appsTgOff' : 'comp.notify.instant.tgOff'
  if (ownSheet && p.telegramReady) return devices ? 'comp.notify.instant.appsConnect' : 'comp.notify.instant.connect'
  return 'comp.notify.instant.apps'
}

export function NotifySheet({ userId, name, onClose }: NotifySheetProps) {
  const t = useT()
  const isAdmin = Boolean(useSession().user?.isAdmin)
  const id = useId()
  const [state, setState] = useState<State>({ status: 'loading' })
  // the address as saved on the server (a typed one is saved before its letter)
  const [savedEmail, setSavedEmail] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [note, setNote] = useState('')
  const [codeSent, setCodeSent] = useState(false)
  const [code, setCode] = useState('')
  // the push topics switched here (a save names these and no others)
  const touched = useRef<Set<string>>(new Set())

  useEffect(() => {
    const ac = new AbortController()
    touched.current = new Set()
    getNotifyPrefs(userId, ac.signal).then(
      (prefs) => {
        setState({ status: 'ready', prefs })
        setSavedEmail(prefs.email)
      },
      (e: unknown) => !ac.signal.aborted && setState({ status: 'error', message: errorText(e, t('comp.notify.loadFailed')) }),
    )
    return () => ac.abort()
  }, [userId, t])

  const prefs = state.status === 'ready' ? state.prefs : null
  // the topics told at once have a section of their own, shown while something can carry them (a device, Telegram)
  const instant = prefs?.instantTopics ?? []
  const pushTopics = prefs?.push?.topics ?? []
  const carried =
    (prefs?.push?.devices.length ?? 0) > 0 || Boolean(prefs?.telegramLinked) || (userId === undefined && Boolean(prefs?.telegramReady))
  const instantRows = carried ? pushTopics.filter((x) => instant.includes(x.topic)) : []
  const appRows = pushTopics.filter((x) => !instant.includes(x.topic))
  const change = (patch: Partial<NotifyPrefs>) => setState((s) => (s.status === 'ready' ? { status: 'ready', prefs: { ...s.prefs, ...patch } } : s))
  const failed = (e: unknown, fallback: Key) => setError(errorText(e, t(fallback)))

  const autosave = useAutosave<NotifyPrefs>(
    async (p) => {
      const out = await saveNotifyPrefs(inputOf(p, touched.current), userId)
      setSavedEmail(out.email)
      // keep what is being edited; take the server's word on the address
      setState((s) => (s.status === 'ready' ? { status: 'ready', prefs: { ...s.prefs, verified: out.verified, bounced: out.bounced } } : s))
    },
    (e) => failed(e, 'comp.notify.saveFailed'),
  )
  /** A switch: shown and saved at once. */
  const flip = (patch: Partial<NotifyPrefs>) => {
    if (!prefs) return
    const next = { ...prefs, ...patch }
    setState({ status: 'ready', prefs: next })
    setError('')
    autosave.schedule(next)
  }
  /** The address is saved when the field is left (or before its letter). */
  const commitEmail = () => {
    if (prefs && prefs.email.trim() !== savedEmail) autosave.schedule(prefs)
  }
  const done = async () => {
    commitEmail()
    await autosave.flush()
    onClose()
  }

  /** A push topic's switch: shown and saved at once, as the others. */
  const flipPush = (topic: string, on: boolean) => {
    const push = prefs?.push
    if (!push) return
    touched.current.add(topic)
    flip({ push: { ...push, topics: push.topics.map((x) => (x.topic === topic ? { ...x, on } : x)) } })
  }

  /** «Удалить»: the device is let go of (its app stops hearing by push) and leaves the list. */
  const removeDevice = async (kid: string) => {
    setBusy(true)
    setError('')
    try {
      await removePushDevice(kid)
      setState((s) =>
        s.status === 'ready' && s.prefs.push
          ? { status: 'ready', prefs: { ...s.prefs, push: { ...s.prefs.push, devices: s.prefs.push.devices.filter((d) => d.kid !== kid) } } }
          : s,
      )
    } catch (e) {
      failed(e, 'comp.notify.push.removeFailed')
    } finally {
      setBusy(false)
    }
  }

  const adminUnlink = async () => {
    setBusy(true)
    setError('')
    try {
      const p = await unlinkTelegram(userId)
      change({ telegramLinked: p.telegramLinked, telegramName: p.telegramName })
    } catch (e) {
      failed(e, 'comp.notify.tg.unlinkFailed')
    } finally {
      setBusy(false)
    }
  }

  const sendLetter = async () => {
    if (!prefs) return
    setBusy(true)
    setError('')
    setNote('')
    try {
      // the letter goes to the saved address: save what was typed first
      let p = prefs
      if (prefs.email.trim() !== savedEmail) {
        p = await saveNotifyPrefs(inputOf(prefs, touched.current), userId)
        setSavedEmail(p.email)
        change({ email: p.email, verified: p.verified })
      }
      await sendNotifyVerification(userId)
      setCodeSent(true)
      setNote(t('comp.notify.sent', { email: p.email }))
    } catch (e) {
      failed(e, 'comp.notify.sendFailed')
    } finally {
      setBusy(false)
    }
  }

  const confirm = async () => {
    setBusy(true)
    setError('')
    try {
      const p = await confirmNotifyCode(code.trim(), userId)
      // the toggles keep what is being edited
      setState((s) => (s.status === 'ready' ? { status: 'ready', prefs: { ...s.prefs, verified: p.verified } } : s))
      setCodeSent(false)
      setCode('')
      setNote('')
    } catch (e) {
      failed(e, 'comp.notify.confirmFailed')
    } finally {
      setBusy(false)
    }
  }

  const email = prefs?.email.trim() ?? ''
  const confirmed = !!prefs && prefs.verified && email === savedEmail
  return (
    <Sheet
      title={name ? t('comp.notify.titleFor', { name }) : t('comp.notify.title')}
      role="dialog"
      size="wide"
      busy={busy}
      onCancel={() => void done()}
      closeButton={false}
      actions={[{ label: t('common.done'), kind: 'primary', run: () => void done() }]}
    >
      <div className={styles.form}>
        {state.status === 'loading' && (
          <p className={styles.hint} role="status">
            {t('common.loading')}
          </p>
        )}
        {state.status === 'error' && (
          <InlineError>
            {state.message}
          </InlineError>
        )}
        {prefs && (
          <>
            {!prefs.mailReady && <Notice>{t('comp.notify.noMail')}</Notice>}
            <section className={styles.section}>
              <TextField
                label={t('comp.notify.email')}
                type="email"
                autoComplete="email"
                inputMode="email"
                placeholder="name@example.com"
                value={prefs.email}
                onChange={(e) => change({ email: e.target.value })}
                onBlur={commitEmail}
              />
              <p className={confirmed ? styles.ok : styles.hint} role="status">
                {email === '' ? '' : confirmed ? (
                  <>
                    <Icon name="checkCircle" size={16} /> {t('comp.notify.verified')}
                  </>
                ) : prefs.bounced && email === savedEmail ? (
                  t('comp.notify.bounced')
                ) : (
                  t('comp.notify.unverified')
                )}
              </p>
              {!confirmed && (
                <div className={styles.row}>
                  <Button size="small" variant="secondary" icon="send" disabled={busy || !prefs.mailReady || email === ''} onClick={() => void sendLetter()}>
                    {t('comp.notify.sendLetter')}
                  </Button>
                </div>
              )}
              {note && <p className={styles.hint}>{note}</p>}
              {/* a choice only where there is one: an address and Telegram, or mail turned off before */}
              {email !== '' && (prefs.telegramLinked || prefs.emailOn === false) && (
                <GroupedSection>
                  <ListRow label={t('comp.notify.emailOn')}>
                    <Toggle label={t('comp.notify.emailOn')} checked={prefs.emailOn !== false} onChange={(emailOn) => flip({ emailOn })} />
                  </ListRow>
                </GroupedSection>
              )}
              {codeSent && !confirmed && (
                <div className={styles.codeRow}>
                  <TextField
                    label={t('comp.notify.code')}
                    inputMode="numeric"
                    autoComplete="one-time-code"
                    maxLength={6}
                    value={code}
                    onChange={(e) => setCode(e.target.value)}
                  />
                  <Button size="small" variant="primary" disabled={busy || code.trim().length !== 6} onClick={() => void confirm()}>
                    {t('comp.notify.confirm')}
                  </Button>
                </div>
              )}
            </section>
            {/* a kid's Telegram is not offered; a chat linked before the profile became a kid can still be let go */}
            {userId !== undefined && prefs.telegramLinked && (
              <section className={styles.section} aria-labelledby={`${id}-tg`}>
                <h3 className={styles.label} id={`${id}-tg`}>
                  {t('comp.notify.tg.title')}
                </h3>
                <p className={styles.ok} role="status">
                  <Icon name="checkCircle" size={16} />{' '}
                  {prefs.telegramName ? t('comp.notify.tg.connected', { name: prefs.telegramName }) : t('comp.notify.tg.connectedNoName')}
                </p>
                <div className={styles.row}>
                  <Button size="small" variant="secondary" disabled={busy} onClick={() => void adminUnlink()}>
                    {t('comp.notify.tg.adminUnlink')}
                  </Button>
                </div>
              </section>
            )}
            {/* a kid's Telegram is not offered: its settings are its parent's */}
            {userId === undefined && (
              <NotifyTelegram
                prefs={prefs}
                onLinked={(p) =>
                  change({ telegramLinked: p.telegramLinked, telegramName: p.telegramName, telegramOn: p.telegramOn, telegramReady: p.telegramReady })
                }
                onToggle={(telegramOn) => flip({ telegramOn })}
                onError={setError}
              />
            )}
            <GroupedSection
              id={`${id}-topics`}
              title={t('comp.notify.topics')}
              footer={
                <>
                  {t('comp.notify.digest')}
                  {/* a server setting: only the admin can do anything about it */}
                  {!prefs.publicLinks && isAdmin && (
                    <>
                      {' '}
                      {t('comp.notify.noLinks')} <Link to={PUBLIC_ADDRESS_PATH}>{t('comp.notify.setUrl')}</Link>
                    </>
                  )}
                </>
              }
            >
              {prefs.topics.map((topic) => {
                const l = topicLabel(topic)
                if (!l) return null
                const hintId = l.hint ? `${id}-${topic}-hint` : undefined
                return (
                  <ListRow key={topic} label={t(l.label)} hint={l.hint ? t(l.hint) : undefined} hintId={hintId}>
                    <Toggle label={t(l.label)} checked={Boolean(prefs[topic as keyof NotifyPrefs])} describedBy={hintId} onChange={(on) => flip({ [topic]: on })} />
                  </ListRow>
                )
              })}
              {prefs.addonTopics?.map((a) => (
                <ListRow key={`${a.addon}:${a.topic}`} label={a.title}>
                  <Toggle
                    label={a.title}
                    checked={a.on}
                    onChange={(on) => flip({ addonTopics: prefs.addonTopics?.map((x) => (x.addon === a.addon && x.topic === a.topic ? { ...x, on } : x)) })}
                  />
                </ListRow>
              ))}
              <ListRow label={t('comp.notify.quiet')}>
                <Toggle label={t('comp.notify.quiet')} checked={prefs.quietHours} onChange={(quietHours) => flip({ quietHours })} />
              </ListRow>
            </GroupedSection>
            {instantRows.length > 0 && (
              <GroupedSection
                id={`${id}-instant`}
                title={t('comp.notify.instant.title')}
                footer={
                  <>
                    {t(instantWhere(prefs, userId === undefined))}
                    {instantRows.some((x) => x.topic === 'together') && <> {t('comp.notify.instant.night')}</>}
                  </>
                }
              >
                {instantRows.map((x) => (
                  <ListRow key={x.topic} label={x.title}>
                    <Toggle label={x.title} checked={x.on} onChange={(on) => flipPush(x.topic, on)} />
                  </ListRow>
                ))}
              </GroupedSection>
            )}
            {prefs.push && prefs.push.devices.length > 0 && (
              <>
                {appRows.length > 0 && (
                  <GroupedSection id={`${id}-push`} title={t('comp.notify.push.title')}>
                    {appRows.map((x) => (
                      <ListRow key={x.topic} label={x.title}>
                        <Toggle label={x.title} checked={x.on} onChange={(on) => flipPush(x.topic, on)} />
                      </ListRow>
                    ))}
                  </GroupedSection>
                )}
                <GroupedSection id={`${id}-devices`} title={t('comp.notify.push.devices')}>
                  {prefs.push.devices.map((d) => {
                    const deviceName = d.name || APP_NAME
                    const hint = deviceHint(d, (when) => t('comp.notify.push.lastSeen', { when }))
                    return (
                      <ListRow key={d.kid} label={deviceName} hint={hint || undefined}>
                        {/* the list of /me: an administrator opening a kid's cannot let its devices go */}
                        {userId === undefined && (
                          <Button
                            size="small"
                            variant="destructive"
                            disabled={busy}
                            aria-label={t('comp.notify.push.removeDevice', { name: deviceName })}
                            onClick={() => void removeDevice(d.kid)}
                          >
                            {t('comp.notify.push.remove')}
                          </Button>
                        )}
                      </ListRow>
                    )
                  })}
                </GroupedSection>
              </>
            )}
          </>
        )}
        {error && (
          <InlineError>
            {error}
          </InlineError>
        )}
      </div>
    </Sheet>
  )
}
