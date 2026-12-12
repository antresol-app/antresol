// «Настройки»' search field and its results (iOS Settings: a field at the top
// of the list; what it finds is a flat list, each row with the way to it).
// The field stands over the list — a phone's list screen, a wide window's
// sidebar — and while it holds a query the results take the list's place.
// Keyboard: ↓ from the field goes to the results, ↑/↓ move among them, Enter
// opens one (Enter in the field opens the first), Escape empties the field.
import { useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { useNavigate } from 'react-router'
import { addonString } from '../../addons/registry'
import { useAddonSlot } from '../../addons/slots'
import type { Contribution } from '../../addons/registry'
import { useLang, useT, type Key } from '../../i18n'
import { useSession } from '../../state/session'
import { GroupedSection, ListLinkRow } from '../../ui/List'
import { settingsGlyph, settingsTint } from '../../ui/SettingsIcon'
import { TextField } from '../../ui/TextField'
import { buildSettingsIndex, searchSettings, type SearchSection } from './settingsIndex'
import styles from './Manage.module.css'

/** The most rows a query shows: past them it is a better query that helps. */
const MAX_RESULTS = 50

export function SettingsSearch({
  sections,
  groupTitles,
  addonGroup,
  small,
  frame = (node) => node,
  children,
}: {
  /** The sections this server has (Manage.tsx's useSections). */
  sections: SearchSection[]
  /** A group's name by its id. */
  groupTitles: Record<string, Key>
  /** The group of an addon's tile. */
  addonGroup: (tile: Contribution<'manageTiles'>) => string
  /** The sidebar's smaller field. */
  small?: boolean
  /** What the list and the results are drawn in (the sidebar's scrolling panel). */
  frame?: (node: ReactNode) => ReactNode
  /** The list, while the field is empty. */
  children: ReactNode
}) {
  const t = useT()
  const lang = useLang()
  const navigate = useNavigate()
  const { user } = useSession()
  const tiles = useAddonSlot('manageTiles')
  const [query, setQuery] = useState('')
  const field = useRef<HTMLInputElement>(null)
  const list = useRef<HTMLDivElement>(null)

  const index = useMemo(
    () =>
      buildSettingsIndex(t, {
        userName: user?.name ?? t('manage.profile'),
        sections,
        tiles: tiles.map((tile) => ({
          to: tile.to.startsWith('/') ? tile.to : `/addons/${tile.addonId}/${tile.to}`,
          label: addonString(tile.addonId, lang, tile.label),
          glyph: settingsGlyph(tile.icon),
          tint: settingsTint(tile.tint),
          group: addonGroup(tile),
        })),
        groupTitle: (g) => (groupTitles[g] ? t(groupTitles[g]) : g),
      }),
    // the catalog of the language on the screen: t changes with it
    [t, lang, user?.name, sections, tiles, groupTitles, addonGroup],
  )
  const results = useMemo(() => searchSettings(index, query).slice(0, MAX_RESULTS), [index, query])
  const q = query.trim()

  const links = () => [...(list.current?.querySelectorAll<HTMLElement>('a[href]') ?? [])]
  const onFieldKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown' && results.length) {
      e.preventDefault()
      links()[0]?.focus()
    } else if (e.key === 'Enter' && results[0]) {
      e.preventDefault()
      open(results[0].to)
    }
  }
  const onListKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp' && e.key !== 'Escape') return
    e.preventDefault()
    if (e.key === 'Escape') {
      setQuery('')
      field.current?.focus()
      return
    }
    const all = links()
    const at = all.indexOf(document.activeElement as HTMLElement)
    const next = e.key === 'ArrowDown' ? at + 1 : at - 1
    if (next < 0) field.current?.focus()
    else all[Math.min(next, all.length - 1)]?.focus()
  }
  const open = (to: string) => {
    setQuery('')
    navigate(to)
  }

  return (
    <>
      <div role="search" className={small ? styles.searchSmall : styles.search}>
        <TextField
          ref={field}
          type="search"
          size={small ? 'small' : 'regular'}
          label={t('manage.search.label')}
          hideLabel
          placeholder={t('manage.search.placeholder')}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onClear={() => (setQuery(''), field.current?.focus())}
          onKeyDown={onFieldKey}
          autoComplete="off"
          spellCheck={false}
          enterKeyHint="search"
        />
      </div>
      {frame(
        q ? (
          <div ref={list} onKeyDown={onListKey} aria-label={t('manage.search.results')} role="region" className={styles.searchResults}>
            {results.length ? (
              <GroupedSection>
                {results.map((r) => (
                  <ListLinkRow key={r.id} to={r.to} icon={r.glyph} tint={r.tint} label={r.title} hint={r.crumbs.join(' › ')} onOpen={() => setQuery('')} />
                ))}
              </GroupedSection>
            ) : (
              <p className={styles.searchNone} role="status">
                {t('manage.search.none', { q })}
              </p>
            )}
          </div>
        ) : (
          children
        ),
      )}
    </>
  )
}
