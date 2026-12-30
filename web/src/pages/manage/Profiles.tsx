// «Профили»: who uses Vault. Create, rename, change the avatar, make a
// profile a kid's (with an age limit) or an administrator, set a password,
// set its «Звук и субтитры» and «Экранное время» (a kid's only here), delete
// (with a confirmation). «Добавить» also makes a «Семья» (the household's shared
// profile: a name, an avatar, a password and an age limit); a person's profile
// says which Families it is «В Семье», and a Family's sheet lists every person
// with a switch for who is a member (applied with «Создать» / «Сохранить»).
// /manage/profiles?add=family opens the new Family's sheet (the link of the TV
// sign-in's «Создать Семью» hint). «Устройства всех профилей»: the server's list of
// signed-in apps and browsers (a profile's own are in its «Настройки»). «Вход на ТВ»
// under it: whether a TV asks at every change of profile or remembers everyone
// who signed in on it (a server that has no such setting has no row).
// The machines' profiles (the server's own checks, `vault service-profile`)
// are not listed: there is nothing to do with them here.
import { APP_NAME } from '../../brand'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useSearchParams } from 'react-router'
import { createUser, deleteUser, getScreenLimited, getSettings, getUsers, removeUserPhoto, resetAppPassword, setFamilyMember, setUserPhoto, updateUser, type UserInput, errorText } from '../../api/client'
import type { ScreenLimited, User } from '../../api/types'
import { Avatar } from '../../components/Avatar'
import { AVATAR_COLORS, AvatarEditor, type PhotoChange } from '../../components/AvatarEditor'
import { Button } from '../../ui/Button'
import { IconButton } from '../../ui/IconButton'
import { Icon } from '../../components/Icon'
import { PlaybackPrefsSheet } from '../../components/PlaybackPrefsSheet'
import { NotifySheet } from '../../components/NotifySheet'
import { DevicesSheet } from '../../components/DevicesSheet'
import { GroupedSection, ListLinkRow, ListRow } from '../../ui/List'
import { ScreenTimeSheet } from '../../components/ScreenTimeSheet'
import { TVSignInSheet } from './TVSignInSheet'
import { Notice } from '../../ui/Notice'
import { Sheet } from '../../ui/Sheet'
import { TextField } from '../../ui/TextField'
import { Menu, MenuItem, MenuSeparator } from '../../ui/Menu'
import { Select } from '../../ui/Select'
import { Toggle } from '../../ui/Toggle'
import { session, useSession } from '../../state/session'
import { useMediaQuery } from '../../state/useMediaQuery'
import { t, useT } from '../../i18n'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'
import styles from './Profiles.module.css'

const RATINGS = ['0+', '6+', '12+', '16+', '18+']

/** A rating's place in RATINGS (a stricter limit is lower); one we do not know is the loosest. */
const strictness = (r: string) => {
  const i = RATINGS.indexOf(r)
  return i < 0 ? RATINGS.length : i
}

/** The profiles that are members of the Family `f` (each lists it in `families`). */
const membersOf = (list: User[], f: User) => list.filter((p) => p.families?.includes(f.id))

/** A person (not a Family, a managed account or a machine) can be a member of a Family. */
const canBeMember = (p: User) => !p.isFamily && !p.ownerId && !p.service

/**
 * A child among the Family's members can pick it on the TV: that is safe
 * when the Family asks for a password, or when its age limit is as strict as
 * the child's own (a kid with no limit of its own is held to 12+).
 */
function familyOpenToKids(members: User[], hasPassword: boolean, rating: string) {
  if (hasPassword) return false
  return members.some((m) => m.isKid && (!rating || strictness(rating) > strictness(m.maxRating || '12+')))
}

function role(u: User, members: number) {
  if (u.isFamily) return t('profiles.role.family', { count: members })
  if (u.isAdmin) return t('common.role.admin')
  if (u.isKid) return t('profiles.role.kid', { rating: u.maxRating || '12+' })
  return u.hasPassword ? '' : t('profiles.role.noPassword')
}

/** Profiles without a password sign in only from the home network. */
export const lanOnlyHint = () => t('profiles.lanOnlyHint')

/** `family`: a new profile is a «Семья» (an existing one has `user.isFamily`). */
type Edit = { user: User | null; family?: boolean } | null

export function Profiles() {
  const t = useT()
  const { user: me } = useSession()
  // five round buttons in a row leave a profile's name no room beside the sidebar of a narrow tablet
  const compact = useMediaQuery('(max-width: 799px)')
  const [list, setList] = useState<User[] | null>(null)
  const [error, setError] = useState('')
  const [edit, setEdit] = useState<Edit>(null)
  const [removing, setRemoving] = useState<User | null>(null)
  const [playback, setPlayback] = useState<User | null>(null)
  // a kid's «Уведомления на почту» are the admin's (an adult sets its own)
  const [notify, setNotify] = useState<User | null>(null)
  // a kid's «Экранное время»: usage, limits, the day's bonus
  const [screen, setScreen] = useState<User | null>(null)
  // «Устройства всех профилей»: the server's list of devices
  const [devices, setDevices] = useState(false)
  // «Вход на ТВ»: the server's choice (null: not known, no row: an older server, or not an administrator) and its sheet
  const [tvRemember, setTVRemember] = useState<boolean | null>(null)
  const [tvSignIn, setTVSignIn] = useState(false)
  const [params, setParams] = useSearchParams()

  // kids with screen-time rules and the profiles open without a password (a way around them)
  const [limited, setLimited] = useState<ScreenLimited | null>(null)
  const load = useCallback(() => {
    getUsers().then(setList, (e: unknown) => setError(errorText(e, t('common.loadFailed'))))
    getScreenLimited().then(setLimited, () => setLimited(null))
  }, [])
  const openTo = (kid: User) =>
    limited?.userIds.includes(kid.id) ? limited.passwordless.filter((p) => p.id !== kid.id).map((p) => p.name) : []
  useEffect(() => {
    document.title = `${t('manage.section.profiles')} — ${APP_NAME}`
    load()
  }, [load, t])
  useEffect(() => {
    const ac = new AbortController()
    getSettings(ac.signal).then(
      (v) => setTVRemember(v.tvRememberProfiles ?? null),
      () => undefined, // no row
    )
    return () => ac.abort()
  }, [])
  // ?add=family (the «Создать» of the TV sign-in's hint): the new Family's sheet, over the list once it is read
  useEffect(() => {
    if (params.get('add') !== 'family' || (!list && !error)) return
    setEdit({ user: null, family: true })
    const rest = new URLSearchParams(params)
    rest.delete('add')
    setParams(rest, { replace: true })
  }, [params, setParams, list, error])

  return (
    <section aria-labelledby="profiles-title">
      <header className={m.header}>
        <h2 id="profiles-title" className={m.title}>
          {t('manage.section.profiles')}
        </h2>
        <div className={m.headerActions}>
          <Menu label={t('profiles.add')} placement="bottom-end" trigger={(p) => <Button {...p} size="small" icon="plus">{t('profiles.add')}</Button>}>
            {(close) => (
              <>
                <MenuItem label={t('profiles.new')} onSelect={() => (close(false), setEdit({ user: null }))} />
                <MenuItem label={t('profiles.addFamily')} onSelect={() => (close(false), setEdit({ user: null, family: true }))} />
              </>
            )}
          </Menu>
        </div>
      </header>
      {error && (
        <div className={m.problem} role="alert">
          {error}
        </div>
      )}
      {!list && !error && (
        <div className={m.spinnerRow} role="status">
          <Spinner track className={m.spinner} /> {t('downloads.loading')}
        </div>
      )}
      {list && (
        <ul className={m.group}>
          {list.map((u) => (
            <li key={u.id} className={m.row}>
              <Avatar name={u.name} avatar={u.avatar} photo={u.photo} size={40} />
              <div className={m.rowText}>
                <p className={m.rowLabel}>
                  {u.name}
                  {u.id === me?.id && <span className={styles.me}> · {t('profiles.you')}</span>}
                </p>
                {role(u, membersOf(list, u).length) && <p className={m.rowHint}>{role(u, membersOf(list, u).length)}</p>}
                {u.isKid && openTo(u).length > 0 && (
                  <p className={styles.warning}>{t('comp.screen.passwordless', { names: openTo(u).join(', ') })}</p>
                )}
              </div>
              <div className={m.rowControl}>
                {compact ? (
                  // a phone: one «⋯» (five round buttons crushed the row's text)
                  <Menu
                    label={t('profiles.actions', { name: u.name })}
                    placement="bottom-end"
                    trigger={(p) => <IconButton {...p} size="sm" icon="ellipsis" label={t('profiles.actions', { name: u.name })} />}
                  >
                    {(close) => (
                      <>
                        <MenuItem icon={<Icon name="pencil" size={16} />} label={t('profiles.edit')} onSelect={() => (close(false), setEdit({ user: u }))} />
                        <MenuItem icon={<Icon name="captions" size={16} />} label={t('profiles.playback')} onSelect={() => (close(false), setPlayback(u))} />
                        {u.isKid && <MenuItem icon={<Icon name="send" size={16} />} label={t('profiles.notify')} onSelect={() => (close(false), setNotify(u))} />}
                        {u.isKid && <MenuItem icon={<Icon name="clock" size={16} />} label={t('comp.screen.title')} onSelect={() => (close(false), setScreen(u))} />}
                        <MenuSeparator />
                        <MenuItem
                          destructive
                          icon={<Icon name="trash" size={16} />}
                          label={t('comp.delete.menu')}
                          disabled={u.id === me?.id}
                          onSelect={() => (close(false), setRemoving(u))}
                        />
                      </>
                    )}
                  </Menu>
                ) : (
                  <>
                    {/* a kid's two extra buttons go first: the buttons that every row has stay on the right edge, in the same columns */}
                    {u.isKid && (
                      <>
                        <IconButton size="sm" icon="send" label={t('profiles.notifyAria', { name: u.name })} tooltip={t('profiles.notify')} onClick={() => setNotify(u)} />
                        <IconButton size="sm" icon="clock" label={t('comp.screen.aria', { name: u.name })} tooltip={t('comp.screen.title')} onClick={() => setScreen(u)} />
                      </>
                    )}
                    <Button size="small" variant="secondary" icon="pencil" onClick={() => setEdit({ user: u })}>
                      {t('profiles.edit')}
                    </Button>
                    <IconButton size="sm" icon="captions" label={t('profiles.playbackAria', { name: u.name })} tooltip={t('profiles.playback')} onClick={() => setPlayback(u)} />
                    <IconButton size="sm" icon="trash" label={t('profiles.deleteAria', { name: u.name })} disabled={u.id === me?.id} onClick={() => setRemoving(u)} />
                  </>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
      {list && (
        // the server's list of devices: every profile's (a profile's own «Устройства» are its own)
        <GroupedSection className={styles.devices}>
          <ListLinkRow icon="devices" tint="blue" label={t('profiles.devices')} onOpen={() => setDevices(true)} />
          {tvRemember !== null && (
            <ListLinkRow
              icon="tv"
              tint="indigo"
              label={t('profiles.tvSignIn')}
              value={t(tvRemember ? 'profiles.tvSignIn.rememberShort' : 'profiles.tvSignIn.askShort')}
              onOpen={() => setTVSignIn(true)}
            />
          )}
        </GroupedSection>
      )}
      {devices && <DevicesSheet all onClose={() => setDevices(false)} />}
      {tvSignIn && tvRemember !== null && <TVSignInSheet remember={tvRemember} onSaved={setTVRemember} onClose={() => setTVSignIn(false)} />}
      {edit && (
        <ProfileSheet
          user={edit.user}
          newFamily={!!edit.family}
          families={list?.filter((p) => p.isFamily) ?? []}
          people={list?.filter(canBeMember) ?? []}
          onMembership={load}
          onClose={(changed) => {
            setEdit(null)
            // a save that got part of the way (the profile made, a member not yet) changed what the list shows
            if (changed) load()
          }}
          onSaved={(u) => {
            setEdit(null)
            load()
            if (u.id === me?.id) void session.bootstrap()
          }}
        />
      )}
      {playback && <PlaybackPrefsSheet userId={playback.id} name={playback.name} onClose={() => setPlayback(null)} />}
      {notify && <NotifySheet userId={notify.id} name={notify.name} onClose={() => setNotify(null)} />}
      {screen && <ScreenTimeSheet userId={screen.id} name={screen.name} onClose={() => setScreen(null)} />}
      {removing && (
        <Sheet
          title={t('profiles.deleteConfirm', { name: removing.name })}
          message={t('profiles.deleteText')}
          icon={<Icon name="trash" size={34} strokeWidth={1.6} />}
          onCancel={() => setRemoving(null)}
          actions={[
            { label: t('common.cancel'), kind: 'cancel', run: () => setRemoving(null) },
            {
              label: t('common.delete'),
              kind: 'destructive',
              run: () => {
                const u = removing
                setRemoving(null)
                deleteUser(u.id).then(load, (e: unknown) => setError(errorText(e, t('mfiles.deleteFailed'))))
              },
            },
          ]}
        />
      )}
    </section>
  )
}

function ProfileSheet({
  user,
  newFamily,
  families,
  people,
  onMembership,
  onClose,
  onSaved,
}: {
  user: User | null
  /** A new profile is a «Семья». */
  newFamily: boolean
  /** Every Family there is (a person's «В Семье»). */
  families: User[]
  /** Every profile that can be a member of a Family (a Family's switches). */
  people: User[]
  /** A member was added or removed: the list is read again. */
  onMembership: () => void
  /** `changed`: something was saved before the sheet was closed without finishing. */
  onClose: (changed: boolean) => void
  onSaved: (u: User) => void
}) {
  const t = useT()
  const isFamily = newFamily || !!user?.isFamily
  const [name, setName] = useState(user?.name ?? (newFamily ? t('profiles.familyName') : ''))
  // «В Семье»: the Families this person is in, changed at once (each switch is one request)
  const [inFamilies, setInFamilies] = useState<number[]>(user?.families ?? [])
  const [pendingFamily, setPendingFamily] = useState<number | null>(null)
  // the photo's staged change, applied with Save; `created` is the profile once it exists, so a retry after a failed photo updates it instead of creating it twice
  const [photoChange, setPhotoChange] = useState<PhotoChange>(null)
  const [created, setCreated] = useState<User | null>(null)
  // a Family's members: the switches (applied with Save), and what the server has of them
  // (every request that went through is entered, so a retry sends only what is left: a holder made once, changed in place)
  const [memberIds, setMemberIds] = useState<Set<number>>(() => new Set(user?.isFamily ? people.filter((p) => p.families?.includes(user.id)).map((p) => p.id) : []))
  const [onServer] = useState(() => new Set(memberIds))
  const saved = useRef(false)
  const [avatar, setAvatar] = useState(user?.avatar ?? AVATAR_COLORS[Math.floor(Math.random() * AVATAR_COLORS.length)]!)
  const [kid, setKid] = useState(user?.isKid ?? false)
  const [admin, setAdmin] = useState(user?.isAdmin ?? false)
  const [rating, setRating] = useState(user?.maxRating ?? '')
  const [hidden, setHidden] = useState(user?.hideProgress ?? false)
  const [kindle, setKindle] = useState(user?.kindleEmail ?? '')
  const [password, setPassword] = useState('')
  const [dropPassword, setDropPassword] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [appReset, setAppReset] = useState('')
  const hasPassword = (user?.hasPassword ?? false) && !dropPassword
  // an administrator needs a password of 10 or more; a profile that becomes one sets a new one
  const needsPassword = admin && !password && (!hasPassword || !user?.isAdmin)
  const minPassword = admin ? 10 : 4
  const tooShort = password !== '' && [...password].length < minPassword
  // the server ends the profile's API keys and IPTV links with any change of its password, the first one
  // included; the form says so of what the profile has (a kid has no keys, and is told of neither)
  // [with a new password, with none]
  const ends = kid
    ? undefined
    : user?.apiKeys && user.iptvLinks
      ? (['profiles.passwordEndsBoth', 'profiles.passwordDroppedBoth'] as const)
      : user?.apiKeys
        ? (['profiles.passwordEndsKeys', 'profiles.passwordDroppedKeys'] as const)
        : user?.iptvLinks
          ? (['profiles.passwordEndsLinks', 'profiles.passwordDroppedLinks'] as const)
          : undefined
  const passwordHint = () => {
    if (password && ends) return t(ends[0])
    if (admin) return t('profiles.adminPassword')
    if (dropPassword) return t(ends ? ends[1] : 'profiles.passwordDropped')
    return hasPassword ? undefined : lanOnlyHint()
  }
  const canJoin = !!user && canBeMember(user) && families.length > 0
  const joinFamily = async (f: User, on: boolean) => {
    if (!user) return
    setPendingFamily(f.id)
    setError('')
    try {
      await setFamilyMember(f.id, user.id, on)
      setInFamilies((cur) => (on ? [...cur.filter((id) => id !== f.id), f.id] : cur.filter((id) => id !== f.id)))
      onMembership()
    } catch (e) {
      setError(errorText(e, t('profiles.saveFailed')))
    } finally {
      setPendingFamily(null)
    }
  }

  /** Puts the switches on the server for the Family `familyId`, one request at a time: the ones taken out first. */
  const applyMembers = async (familyId: number) => {
    const have = onServer
    for (const id of [...have].filter((id) => !memberIds.has(id))) {
      await setFamilyMember(familyId, id, false)
      have.delete(id)
    }
    for (const p of people.filter((p) => memberIds.has(p.id) && !have.has(p.id))) {
      await setFamilyMember(familyId, p.id, true)
      have.add(p.id)
    }
  }

  const save = async () => {
    setBusy(true)
    setError('')
    const target = user ?? created
    const body: Partial<UserInput> = { name: name.trim(), avatar, isKid: kid, isAdmin: admin, maxRating: kid || isFamily ? rating : '' }
    if (user && !isFamily) {
      body.hideProgress = hidden
      body.kindleEmail = kindle.trim()
    }
    if (newFamily && !target) body.family = true
    if (password) body.password = password
    else if (dropPassword) body.password = ''
    try {
      let u = target ? await updateUser(target.id, body) : await createUser(body as UserInput)
      saved.current = true
      if (!target) setCreated(u)
      if (isFamily) await applyMembers(u.id)
      if (photoChange?.kind === 'set') u = await setUserPhoto(u.id, photoChange.blob)
      else if (photoChange?.kind === 'remove' && u.photo) u = await removeUserPhoto(u.id)
      onSaved(u)
    } catch (e) {
      setError(errorText(e, t('profiles.saveFailed')))
    } finally {
      setBusy(false)
    }
  }

  // not while a save is in flight: its answer (a member that failed) would have no sheet to show in
  const close = () => {
    if (!busy) onClose(saved.current)
  }
  // the members the switches are on for (the kid notice follows them)
  const chosen = people.filter((p) => memberIds.has(p.id))

  return (
    <Sheet
      title={user ? t('profiles.editTitle') : newFamily ? t('profiles.addFamily') : t('profiles.new')}
      role="dialog"
      size="wide"
      busy={busy}
      onCancel={close}
      actions={[
        { label: t('common.cancel'), kind: 'cancel', disabled: busy, run: close },
        { label: user || created ? t('common.save') : t('common.create'), kind: 'primary', disabled: !name.trim() || needsPassword || tooShort, run: () => void save() },
      ]}
    >
      <div className={styles.form}>
        <AvatarEditor name={name} avatar={avatar} onAvatar={setAvatar} photo={user?.photo} change={photoChange} onChange={setPhotoChange} />
        <TextField label={t('common.name')} value={name} onChange={(e) => setName(e.target.value)} autoComplete="off" />
        {!isFamily && (
          <div className={styles.switchRow}>
            <p className={m.rowLabel}>{t('common.role.kid')}</p>
            <Toggle label={t('common.role.kid')} checked={kid} onChange={(v) => (setKid(v), v && setAdmin(false))} />
          </div>
        )}
        {(kid || isFamily) && (
          <div className={styles.switchRow}>
            <p className={m.rowLabel}>{t('profiles.maxAge')}</p>
            <Select
              label={t('profiles.ageLimit')}
              placement="bottom-end"
              value={rating}
              options={[{ value: '', label: isFamily ? t('profiles.ageNone') : t('profiles.ageDefault') }, ...RATINGS.map((r) => ({ value: r, label: r }))]}
              onChange={setRating}
            />
          </div>
        )}
        {!kid && !isFamily && (
          <div className={styles.switchRow}>
            <div>
              <p className={m.rowLabel}>{t('common.role.admin')}</p>
              <p className={m.rowHint}>{t('profiles.adminHint')}</p>
            </div>
            <Toggle label={t('common.role.admin')} checked={admin} onChange={setAdmin} />
          </div>
        )}
        {canJoin && (
          <div className={styles.family}>
            {families.map((f) => (
              <div key={f.id} className={styles.switchRow}>
                <p className={m.rowLabel}>{families.length > 1 ? t('profiles.inFamilyNamed', { name: f.name }) : t('profiles.inFamily')}</p>
                <Toggle
                  label={families.length > 1 ? t('profiles.inFamilyNamed', { name: f.name }) : t('profiles.inFamily')}
                  checked={inFamilies.includes(f.id)}
                  disabled={busy || pendingFamily !== null}
                  onChange={(on) => void joinFamily(f, on)}
                />
              </div>
            ))}
            <p className={m.rowHint}>{t('profiles.familyHint')}</p>
          </div>
        )}
        {user && !isFamily && (
          <div className={styles.switchRow}>
            <p className={m.rowLabel}>{t('profiles.hideProgress')}</p>
            <Toggle label={t('profiles.hideProgress')} checked={hidden} onChange={setHidden} />
          </div>
        )}
        {user && !isFamily && (
          <TextField
            label={t('profiles.kindleEmail')}
            type="email"
            value={kindle}
            onChange={(e) => setKindle(e.target.value)}
            autoComplete="off"
            spellCheck={false}
          />
        )}
        <TextField
          label={hasPassword ? t('profiles.newPassword') : t('common.password')}
          type="password"
          revealable
          value={password}
          onChange={(e) => {
            setPassword(e.target.value)
            if (e.target.value) setDropPassword(false)
          }}
          autoComplete="new-password"
          error={tooShort ? t('profiles.tooShort', { n: minPassword }) : undefined}
          hint={passwordHint()}
        />
        {user?.hasPassword && !admin && (
          <div className={styles.switchRow}>
            {dropPassword ? (
              <Button size="small" variant="secondary" onClick={() => setDropPassword(false)}>
                {t('profiles.keepPassword')}
              </Button>
            ) : (
              <Button
                size="small"
                variant="secondary"
                icon="lock"
                onClick={() => {
                  setDropPassword(true)
                  setPassword('')
                }}
              >
                {t('profiles.removePassword')}
              </Button>
            )}
          </div>
        )}
        {user && (
          <div className={styles.actionRow}>
            <div>
              <p className={m.rowLabel}>{t('profiles.appPassword')}</p>
              <p className={m.rowHint} role="status">
                {appReset || t('profiles.appPasswordHint')}
              </p>
            </div>
            <Button
              size="small"
              variant="secondary"
              disabled={busy}
              onClick={() => {
                setError('')
                resetAppPassword(user.id).then(
                  () => setAppReset(t('profiles.appPasswordReset')),
                  (e: unknown) => setError(errorText(e, t('profiles.appPasswordResetFailed'))),
                )
              }}
            >
              {t('profiles.appPasswordResetAction')}
            </Button>
          </div>
        )}
        {isFamily && (
          <>
            {familyOpenToKids(chosen, hasPassword || password !== '', rating) && <Notice>{t('profiles.familyKidHint')}</Notice>}
            {people.length > 0 && (
              <GroupedSection id="family-members-title" title={t('profiles.familyMembers')}>
                {people.map((p) => (
                  <ListRow key={p.id} leading={<Avatar name={p.name} avatar={p.avatar} photo={p.photo} size={32} />} label={p.name}>
                    <Toggle
                      label={p.name}
                      checked={memberIds.has(p.id)}
                      disabled={busy}
                      onChange={(on) =>
                        setMemberIds((cur) => {
                          const next = new Set(cur)
                          if (on) next.add(p.id)
                          else next.delete(p.id)
                          return next
                        })
                      }
                    />
                  </ListRow>
                ))}
              </GroupedSection>
            )}
          </>
        )}
        {error && (
          <p className={styles.error} role="alert">
            {error}
          </p>
        )}
      </div>
    </Sheet>
  )
}
