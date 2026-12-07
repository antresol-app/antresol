// «Вход на телевизоре» (/pair?code=…): the page a phone's camera opens from
// the QR code a TV shows (the TV's own side is in the apps). Behind the
// sign-in gate like every page, so a signed-out phone signs in first and
// comes back here. It shows the device that asks, and the profile it will
// open: «Войти на ТВ как» (the server's choices: oneself, the Families the
// caller is an adult member of, for an admin every profile; one that may not
// be opened is shown with the server's reason); when the TV switches profile
// the request is bound to one and only names it. The one-time «create a
// Family» hint comes with the choices. An older server sends none of this:
// then the caller's own profile, or for an admin a pop-up of any. Then
// «Подтвердить вход» or «Отклонить». A code works once and for five minutes.
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useSearchParams } from 'react-router'
import { errorText, getProfiles } from '../api/client'
import { approvePairing, denyPairing, lookupPairing, markPairHintSeen, type PairChoice, type PairingRequest, type PairTarget } from '../api/pairing'
import type { Profile } from '../api/types'
import { APP_NAME } from '../brand'
import { Avatar } from '../components/Avatar'
import { useT } from '../i18n'
import { useSession } from '../state/session'
import { Button, ButtonLink } from '../ui/Button'
import { GroupedSection, ListRow, ListSelectRow } from '../ui/List'
import { Notice } from '../ui/Notice'
import { Select } from '../ui/Select'
import { TextField } from '../ui/TextField'
import m from './manage/Manage.module.css'
import styles from './Pair.module.css'

type State =
  | { kind: 'enter'; error?: string }
  | { kind: 'loading' }
  | { kind: 'found'; req: PairingRequest; error?: string }
  | { kind: 'approved'; name: string }
  | { kind: 'denied' }

/** The code as typed or scanned: letters and digits, upper case. */
const clean = (s: string) => s.toUpperCase().replace(/[^A-Z0-9]/g, '')

/** The choices of a request, none from an older server. */
const choicesOf = (req: PairingRequest): PairChoice[] | undefined => (req.choices?.length ? req.choices : undefined)

/** The hint the page shows (it sits under the choices: a request bound to a profile has none). */
const hintOf = (req: PairingRequest) => (choicesOf(req) && !req.target ? req.hint || '' : '')

export function Pair() {
  const t = useT()
  const { user } = useSession()
  const [params, setParams] = useSearchParams()
  const fromUrl = clean(params.get('code') ?? '')
  const [typed, setTyped] = useState(fromUrl)
  const [state, setState] = useState<State>(fromUrl ? { kind: 'loading' } : { kind: 'enter' })
  const [profiles, setProfiles] = useState<Profile[]>([])
  const [target, setTarget] = useState(String(user?.id ?? ''))
  const [picked, setPicked] = useState<number | null>(null)
  const [busy, setBusy] = useState<'' | 'approve' | 'deny'>('')
  const hintSent = useRef(false)

  useEffect(() => {
    document.title = `${t('pair.title')} — ${APP_NAME}`
  }, [t])

  // an admin of an older server (it sends no choices) picks any profile from a pop-up: that is what the list is read for
  const popUp = !!user?.isAdmin && state.kind === 'found' && !state.req.target && !choicesOf(state.req)
  useEffect(() => {
    if (!popUp) return
    getProfiles()
      .then(setProfiles)
      .catch(() => setProfiles([]))
  }, [popUp])

  useEffect(() => {
    if (!fromUrl) return
    let live = true
    setState({ kind: 'loading' })
    setPicked(null)
    lookupPairing(fromUrl)
      .then((req) => live && setState({ kind: 'found', req }))
      .catch((e) => live && setState({ kind: 'enter', error: errorText(e, t('pair.failed')) }))
    return () => {
      live = false
    }
  }, [fromUrl, t])

  // the hint was shown: the server must not tell it again (lookup alone never uses it up).
  // Once per page; a report that failed is made again with the next request that has a hint
  // (between two requests `hint` is '' again, so the effect runs for it).
  const hint = state.kind === 'found' ? hintOf(state.req) : ''
  useEffect(() => {
    if (!hint || hintSent.current) return
    hintSent.current = true
    markPairHintSeen().catch(() => {
      hintSent.current = false
    })
  }, [hint])

  if (!user) return null

  const submit = (e: FormEvent) => {
    e.preventDefault()
    const code = clean(typed)
    if (code) setParams({ code }, { replace: true })
  }

  /** The choice the caller picked (the server's first one until then). */
  const chosenOf = (req: PairingRequest) => {
    const all = choicesOf(req) ?? []
    return all.find((c) => c.id === (picked ?? req.selected)) ?? all[0]
  }

  /** Who the TV is signed in to, and the userId that asks for it (0: the caller's, or the one the request is bound to). */
  const answerOf = (req: PairingRequest): { id?: number; name: string } => {
    if (req.target) return { name: req.target.name }
    const c = chosenOf(req)
    if (c) return { id: c.kind === 'self' ? undefined : c.id, name: c.name }
    const id = Number(target) || user.id
    return { id: id === user.id ? undefined : id, name: profiles.find((p) => p.id === id)?.name ?? user.name }
  }

  /** The profile cannot be opened by the caller (the server says why in the choice's note). */
  const blocked = (req: PairingRequest) => !!(req.target ? choicesOf(req)?.[0] : chosenOf(req))?.disabled

  /** A request bound to a profile: it is named, nothing is picked; if it cannot be opened, the server's reason is under it. */
  const targetSection = (req: PairingRequest, tg: PairTarget) => {
    const note = choicesOf(req)?.[0]
    return (
      <GroupedSection>
        <ListRow leading={<Avatar name={tg.name} avatar={tg.avatar} photo={tg.photo} size={40} />} label={t('pair.targetAsks', { name: tg.name })} />
        {note?.disabled && note.note && (
          <Notice as="li" tone="destructive">
            {note.note}
          </Notice>
        )}
      </GroupedSection>
    )
  }

  /** «Войти на ТВ как»: the server's choices, the picked one checked, and under them the one-time hint. */
  const choicesSection = (req: PairingRequest) => {
    const all = choicesOf(req)
    if (!all) return null
    const chosen = chosenOf(req)
    const nudge = hintOf(req)
    return (
      <GroupedSection title={t('pair.signInAs')}>
        {all.map((c) => (
          <ListSelectRow
            key={c.id}
            leading={<Avatar name={c.name} avatar={c.avatar} photo={c.photo} size={40} />}
            label={c.kind === 'self' ? t('pair.self') : c.name}
            hint={c.disabled ? c.note : c.kind === 'self' ? c.name : c.members?.join(', ')}
            selected={c === chosen}
            disabled={c.disabled}
            onSelect={() => setPicked(c.id)}
          />
        ))}
        {nudge && (
          <Notice
            as="li"
            tone="accent"
            actions={
              nudge === 'create' && (
                <ButtonLink variant="secondary" size="small" to="/manage/profiles?add=family">
                  {t('pair.hintCreate')}
                </ButtonLink>
              )
            }
          >
            <p>{t('pair.hint')}</p>
            {nudge === 'ask-admin' && <p>{t('pair.hintAskAdmin')}</p>}
          </Notice>
        )}
      </GroupedSection>
    )
  }

  const approve = (req: PairingRequest) => {
    const answer = answerOf(req)
    setBusy('approve')
    approvePairing(req.code, answer.id)
      .then(() => setState({ kind: 'approved', name: answer.name }))
      .catch((e) => setState({ kind: 'found', req, error: errorText(e, t('pair.failed')) }))
      .finally(() => setBusy(''))
  }

  const deny = (req: PairingRequest) => {
    setBusy('deny')
    denyPairing(req.code)
      .then(() => setState({ kind: 'denied' }))
      .catch((e) => setState({ kind: 'found', req, error: errorText(e, t('pair.failed')) }))
      .finally(() => setBusy(''))
  }

  const another = () => {
    setTyped('')
    setPicked(null)
    setParams({}, { replace: true })
    setState({ kind: 'enter' })
  }

  return (
    <div className={m.page}>
      <section aria-labelledby="pair-title" className={styles.column}>
        <header className={m.header}>
          <div>
            <h1 id="pair-title" className={m.title}>
              {t('pair.title')}
            </h1>
            <p className={m.subtitle}>{t('pair.lead')}</p>
          </div>
        </header>

        {state.kind === 'enter' && (
          <form className={styles.form} onSubmit={submit}>
            {state.error && (
              <Notice tone="destructive" className={styles.notice}>
                {state.error}
              </Notice>
            )}
            <TextField
              label={t('pair.code')}
              hint={t('pair.codeHint')}
              value={typed}
              onChange={(e) => setTyped(e.target.value.toUpperCase())}
              autoComplete="one-time-code"
              autoCapitalize="characters"
              spellCheck={false}
              maxLength={9}
              autoFocus
            />
            <div className={styles.actions}>
              <Button type="submit" disabled={clean(typed).length !== 6}>
                {t('pair.continue')}
              </Button>
            </div>
          </form>
        )}

        {state.kind === 'loading' && <p className={m.subtitle} aria-busy="true">{t('common.loading')}</p>}

        {state.kind === 'found' && (
          <>
            {state.req.remote && (
              <Notice className={styles.notice} title={t('pair.remoteTitle')}>
                {t('pair.remote')}
              </Notice>
            )}
            {state.error && (
              <Notice tone="destructive" className={styles.notice}>
                {state.error}
              </Notice>
            )}
            <GroupedSection>
              <ListRow label={t('pair.device')}>{state.req.device.name || t('pair.unnamed')}</ListRow>
              {state.req.device.model && <ListRow label={t('pair.model')}>{state.req.device.model}</ListRow>}
              {!state.req.target && !choicesOf(state.req) && (
                <ListRow label={t('pair.profile')}>
                  {user.isAdmin && profiles.length > 1 ? (
                    <Select
                      label={t('pair.profile')}
                      placement="bottom-end"
                      value={target}
                      options={profiles.map((p) => ({ value: String(p.id), label: p.name }))}
                      onChange={(v: string) => setTarget(v)}
                    />
                  ) : (
                    user.name
                  )}
                </ListRow>
              )}
            </GroupedSection>
            {state.req.target ? targetSection(state.req, state.req.target) : choicesSection(state.req)}
            <div className={styles.actions}>
              <Button loading={busy === 'approve'} disabled={busy !== '' || blocked(state.req)} onClick={() => approve(state.req)}>
                {t('pair.approve')}
              </Button>
              <Button variant="secondary" loading={busy === 'deny'} disabled={busy !== ''} onClick={() => deny(state.req)}>
                {t('pair.deny')}
              </Button>
            </div>
          </>
        )}

        {state.kind === 'approved' && (
          <Notice tone="accent" icon="checkCircle" className={styles.notice} title={t('pair.approvedTitle')}>
            {t('pair.approved', { name: state.name })}
          </Notice>
        )}

        {state.kind === 'denied' && (
          <Notice tone="accent" className={styles.notice} title={t('pair.deniedTitle')}>
            {t('pair.denied')}
          </Notice>
        )}

        {(state.kind === 'approved' || state.kind === 'denied') && (
          <div className={styles.actions}>
            <Button variant="secondary" onClick={another}>
              {t('pair.another')}
            </Button>
          </div>
        )}
      </section>
    </div>
  )
}

export default Pair
