// «Вход на ТВ»: what a TV does when the profile changes on it. «Спрашивать»
// (the default): a QR code or a password at every change, as before.
// «Помнить всех»: the TV keeps everyone who signed in on it and switches
// between them without a password (a kid's profile to an adult's still asks).
// The choice is the server's `tvRememberProfiles`, saved at once; a refusal
// is said here and the choice goes back.
import { useState } from 'react'
import { errorText, setTVRememberProfiles } from '../../api/client'
import { useT } from '../../i18n'
import { GroupedSection, ListSelectRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Sheet } from '../../ui/Sheet'

export interface TVSignInSheetProps {
  /** What the server keeps now. */
  remember: boolean
  /** The server kept this choice. */
  onSaved: (remember: boolean) => void
  onClose: () => void
}

export function TVSignInSheet({ remember, onSaved, onClose }: TVSignInSheetProps) {
  const t = useT()
  const [choice, setChoice] = useState(remember)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')

  const pick = (next: boolean) => {
    if (next === choice || saving) return
    const before = choice
    setChoice(next)
    setError('')
    setSaving(true)
    setTVRememberProfiles(next)
      .then(
        (v) => {
          const kept = v.tvRememberProfiles ?? next
          setChoice(kept)
          onSaved(kept)
        },
        (e: unknown) => {
          setChoice(before)
          setError(errorText(e, t('settings.saveFailed')))
        },
      )
      .finally(() => setSaving(false))
  }

  return (
    <Sheet title={t('profiles.tvSignIn')} role="dialog" size="large" noButtons dismissOnOutside onCancel={onClose}>
      <GroupedSection>
        {error && (
          <Notice as="li" tone="destructive">
            {error}
          </Notice>
        )}
        <ListSelectRow label={t('profiles.tvSignIn.ask')} hint={t('profiles.tvSignIn.askHint')} selected={!choice} onSelect={() => pick(false)} />
        <ListSelectRow label={t('profiles.tvSignIn.remember')} hint={t('profiles.tvSignIn.rememberHint')} selected={choice} onSelect={() => pick(true)} />
        <Notice as="li" tone="accent">
          {t('profiles.tvSignIn.kidNote')}
        </Notice>
      </GroupedSection>
    </Sheet>
  )
}
