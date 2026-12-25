// «Настройки сервера → Обработка → Усиление диалогов»: how much louder the
// speech and how much quieter the rest is, for a track with a centre channel
// and for a stereo one, whose speech a model isolates. The switch itself is
// in the player, each profile's own. A change saves at once
// (/api/settings/dialogue) and is heard from the next play or seek.
import { useEffect, useState } from 'react'
import { errorText } from '../../api/client'
import { DIALOGUE_DEFAULTS, getDialogue, saveDialogue, type DialogueGains, type DialogueSettings } from '../../api/dialogue'
import { useT, type Key } from '../../i18n'
import { GroupedSection, ListRow, ListSelectRow } from '../../ui/List'
import { Select } from '../../ui/Select'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'

const SPEECH = [0, 2, 4, 6, 8, 10, 12]
const OTHER = [0, -3, -6, -9, -12, -15, -18]
const GROUPS: { id: keyof DialogueSettings; title: Key }[] = [
  { id: 'surround', title: 'settings.dialogue.surround' },
  { id: 'stereo', title: 'settings.dialogue.stereo' },
]

const withCurrent = (list: number[], v: number) => (list.includes(v) ? list : [...list, v].sort((a, b) => b - a))
/** «+6 дБ», «−6 дБ» (a real minus), «0 дБ». */
const signed = (n: number) => (n > 0 ? `+${n}` : n < 0 ? `−${-n}` : '0')

export function DialogueSection() {
  const t = useT()
  const [s, setS] = useState<DialogueSettings | null>(null)
  const [error, setError] = useState('')

  useEffect(() => {
    const ac = new AbortController()
    getDialogue(ac.signal).then(
      (v) => setS(v),
      (e: unknown) => !ac.signal.aborted && setError(errorText(e, t('settings.dialogue.loadFailed'))),
    )
    return () => ac.abort()
  }, [t])

  const save = (next: DialogueSettings) => {
    const was = s
    setS(next)
    saveDialogue(next).then(
      () => setError(''),
      (e: unknown) => {
        setS(was)
        setError(errorText(e, t('settings.dialogue.saveFailed')))
      },
    )
  }

  if (!s) {
    return (
      <GroupedSection>
        <ListRow label={t('settings.dialogue.group')}>
          {error ? (
            <span className={m.problem} role="alert">
              {error}
            </span>
          ) : (
            <span className={m.spinnerRow} role="status">
              <Spinner track className={m.spinner} />
            </span>
          )}
        </ListRow>
      </GroupedSection>
    )
  }

  const row = (group: keyof DialogueSettings, title: string, what: keyof DialogueGains, list: number[]) => {
    const label = t(what === 'speech' ? 'settings.dialogue.speech' : 'settings.dialogue.other')
    return (
      <ListRow label={label}>
        <Select
          label={`${title}: ${label}`}
          placement="bottom-end"
          value={String(s[group][what])}
          options={withCurrent(list, s[group][what]).map((n) => ({ value: String(n), label: t('settings.dialogue.db', { n: signed(n) }) }))}
          onChange={(v) => save({ ...s, [group]: { ...s[group], [what]: Number(v) } })}
        />
      </ListRow>
    )
  }
  const isDefault = GROUPS.every(({ id }) => s[id].speech === DIALOGUE_DEFAULTS[id].speech && s[id].other === DIALOGUE_DEFAULTS[id].other)

  return (
    <>
      {error && (
        <div className={m.problem} role="alert">
          {error}
        </div>
      )}
      {GROUPS.map(({ id, title }) => (
        <GroupedSection key={id} title={t(title)} id={`dialogue-${id}`}>
          {row(id, t(title), 'speech', SPEECH)}
          {row(id, t(title), 'other', OTHER)}
        </GroupedSection>
      ))}
      <GroupedSection>
        <ListSelectRow tone="accent" label={t('settings.dialogue.reset')} disabled={isDefault} onSelect={() => save(DIALOGUE_DEFAULTS)} />
      </GroupedSection>
    </>
  )
}
