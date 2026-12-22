// «Указать язык»: the language of each audio track of a file, for one that
// does not say it (or says it wrong), or to correct what the server heard. The
// server keeps it beside the file, which is not changed; «Как в файле» / «Не
// указан» takes it back.
import { useState } from 'react'
import { ApiError, errorText, setVocleanLanguages } from '../../api/client'
import type { VocleanAudioTrack, VocleanTrack } from '../../api/types'
import { codecName } from '../../components/optimize/format'
import { locale, useT } from '../../i18n'
import { langCode, languageName } from '../../player/timeline'
import { Checkbox } from '../../ui/Checkbox'
import { GroupedSection, ListRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { Select } from '../../ui/Select'
import { Sheet } from '../../ui/Sheet'
import m from './Manage.module.css'

type T = ReturnType<typeof useT>

// The usual languages, offered first in this order; the player names them.
const COMMON = [
  'rus', 'eng', 'ukr', 'bel', 'kaz', 'ger', 'fre', 'spa', 'ita', 'por', 'pol',
  'dut', 'swe', 'fin', 'cze', 'tur', 'heb', 'ara', 'hin', 'jpn', 'chi', 'kor',
]
// The rest the server takes, with the two-letter code the browser names them by.
const OTHERS: Record<string, string> = {
  nor: 'no', dan: 'da', slo: 'sk', hun: 'hu', rum: 'ro', bul: 'bg', srp: 'sr', hrv: 'hr', slv: 'sl', gre: 'el', per: 'fa',
  tha: 'th', vie: 'vi', ind: 'id', may: 'ms', geo: 'ka', arm: 'hy', aze: 'az', uzb: 'uz', tgk: 'tg', kir: 'ky', tat: 'tt',
  mon: 'mn', lav: 'lv', lit: 'lt', est: 'et', ice: 'is', gle: 'ga', lat: 'la',
}

/** The name of a language in the interface's: the player's, else the browser's («Словенский»). */
export function trackLanguageName(lang: string): string {
  const two = OTHERS[lang.trim().toLowerCase()]
  if (!two) return languageName(lang)
  const name = new Intl.DisplayNames([locale()], { type: 'language' }).of(two) ?? lang.toUpperCase()
  return name.charAt(0).toUpperCase() + name.slice(1)
}

/** Every language that can be stated (ISO 639-2, as the server stores them): the usual ones, then the rest by name. */
export const trackLanguages = (): string[] => [
  ...COMMON,
  ...Object.keys(OTHERS).sort((a, b) => trackLanguageName(a).localeCompare(trackLanguageName(b), locale())),
]

export const channelLabel = (ch: number, t: T): string =>
  !ch ? '' : ch === 1 ? t('player.track.mono') : ch === 2 ? t('player.track.stereo') : ch === 6 ? '5.1' : ch === 8 ? '7.1' : t('player.track.channels', { n: ch })

/** «EAC3 · 5.1 · Комментарий»: what tells a track from the others. */
export const trackFacts = (a: VocleanAudioTrack, t: T): string =>
  [codecName(a.codec), channelLabel(a.channels, t), a.title.trim()].filter(Boolean).join(' · ')

/** The offered code of a stored or tagged language ("ru", "Russian" → "rus"), else the language itself. */
const offered = (lang: string): string => COMMON.find((c) => c === lang || (langCode(lang) && langCode(c) === langCode(lang))) ?? lang

interface Props {
  file: VocleanTrack
  title: string
  onClose: () => void
  /** Saved: how many files took it. */
  onSaved: (files: number) => void
  /** The server would not take it: the file changed or is being replaced (why, in its words). */
  onStale: (why: string) => void
}

export function TrackLanguages({ file, title, onClose, onSaved, onStale }: Props) {
  const t = useT()
  const audio = file.audio ?? []
  const [all] = useState(trackLanguages)
  // '' is the file's own tag
  const [initial] = useState(() => audio.map((a) => (a.stated ? offered(a.lang) : '')))
  const [langs, setLangs] = useState(initial)
  const [season, setSeason] = useState(false)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')

  // the changed tracks; for the whole season the ones already stated too
  const tracks = audio.flatMap((a, i) => (langs[i] !== initial[i] || (season && langs[i] !== '') ? [{ index: a.index, lang: langs[i]! }] : []))

  const save = async () => {
    setBusy(true)
    setProblem('')
    try {
      const r = await setVocleanLanguages(file.fileId, { layout: file.layout ?? '', tracks, season })
      onSaved(r.files)
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) return onStale(e.message)
      setProblem(errorText(e, t('settings.voclean.lang.saveFailed')))
      setBusy(false)
    }
  }

  return (
    <Sheet
      title={t('settings.voclean.lang.set')}
      size="large"
      role="dialog"
      busy={busy}
      onCancel={onClose}
      message={
        <>
          <strong>{title}</strong>
          <br />
          {t('settings.voclean.lang.hint')}
        </>
      }
      actions={[
        { label: t('common.cancel'), kind: 'cancel', run: onClose },
        { label: t('settings.voclean.lang.save'), kind: 'primary', disabled: tracks.length === 0, run: () => void save() },
      ]}
    >
      {problem && <Notice tone="destructive">{problem}</Notice>}
      <GroupedSection>
        {audio.map((a, i) => {
          const name = t('settings.voclean.lang.track', { n: i + 1 })
          const own = trackLanguageName(a.stated ? (a.fileLang ?? '') : a.lang)
          const codes = !langs[i] || all.includes(langs[i]!) ? all : [...all, langs[i]!]
          return (
            <ListRow key={a.index} label={name} hint={trackFacts(a, t)}>
              <Select
                label={name}
                value={langs[i]!}
                placement="bottom-end"
                options={[
                  { value: '', label: own ? t('settings.voclean.lang.asFile', { language: own }) : t('settings.voclean.lang.none') },
                  ...codes.map((c) => ({ value: c, label: trackLanguageName(c) })),
                ]}
                onChange={(v) => setLangs(langs.map((l, k) => (k === i ? v : l)))}
              />
            </ListRow>
          )
        })}
      </GroupedSection>
      {file.kind === 'episode' && (
        <div className={m.sheetChoice}>
          <Checkbox
            label={t('settings.voclean.lang.season')}
            description={t('settings.voclean.lang.season.hint')}
            checked={season}
            disabled={busy}
            onChange={setSeason}
          />
        </div>
      )}
    </Sheet>
  )
}
