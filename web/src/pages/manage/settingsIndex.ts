// «Настройки»' search (iOS Settings has one at the top of its list): every
// section of the list and the settings inside its screen, found by their
// names, their hints and the words people also call them by
// (manage.search.kw.*, in each language's catalog). A result is a flat row
// with the way to it («Медиатека › Обработка»); it opens that screen.
// Pure: the index is built from the sections a server has (Manage.tsx's
// useSections) and the addons' tiles, in the language on the screen.
import type { Key, TFunction } from '../../i18n'
import type { SettingsGlyph, SettingsTint } from '../../ui/SettingsIcon'

/** One thing that can be found: a section, or a setting inside one. */
export interface SettingsEntry {
  /** Unique within the index (the address, plus the setting's key). */
  id: string
  /** The app address it opens. */
  to: string
  /** The name shown. */
  title: string
  /** The way to it, outermost first («Медиатека», «Обработка»). */
  crumbs: string[]
  /** Words it is also found by (hints, keywords); never shown. */
  also: string
  glyph: SettingsGlyph
  tint: SettingsTint
}

/** A section of «Управление»'s list, as Manage.tsx's MANAGE_SECTIONS has it. */
export interface SearchSection {
  to: string
  label: Key
  glyph: SettingsGlyph
  tint: SettingsTint
  group: string
}

/** An addon's tile, its label already in words. */
export interface SearchTile {
  to: string
  label: string
  glyph: SettingsGlyph
  tint: SettingsTint
  group: string
}

/** A setting on a section's screen: its name and the lines that describe it. */
interface Inner {
  title: Key
  also?: Key[]
}

/** The words a section is also found by, by its address under /manage/. */
const KEYWORDS: Record<string, Key | Key[]> = {
  profiles: 'manage.search.kw.profiles',
  requests: 'manage.search.kw.requests',
  'settings/library': 'manage.search.kw.library',
  files: 'manage.search.kw.files',
  processing: ['manage.search.kw.tasks', 'manage.search.kw.optimize'],
  import: 'manage.search.kw.import',
  migrate: 'manage.search.kw.migrate',
  'settings/watching': 'manage.search.kw.watching',
  'settings/music': 'manage.search.kw.music',
  'settings/subtitles': 'manage.search.kw.subtitles',
  channels: 'manage.search.kw.channels',
  health: 'manage.search.kw.health',
  'settings/heavy': 'manage.search.kw.heavy',
  'settings/processing': 'manage.search.kw.processing',
  stats: 'manage.search.kw.stats',
  addons: 'manage.search.kw.addons',
  'settings/ai': 'manage.search.kw.ai',
  'settings/kindle': 'manage.search.kw.kindle',
  'settings/accounts': 'manage.search.kw.accounts',
  'settings/address': 'manage.search.kw.address',
  'settings/external': 'manage.search.kw.external',
}

/** The settings inside each section's screen (Settings.tsx and the sections it draws). */
const INNER: Record<string, Inner[]> = {
  'settings/library': [
    { title: 'settings.metadataLanguage' },
    { title: 'storage.title' },
    { title: 'storage.perms' },
    { title: 'settings.rescan' },
  ],
  'settings/watching': [
    { title: 'settings.remoteQuality' },
    { title: 'settings.myLanguages', also: ['settings.languages'] },
    { title: 'settings.studios' },
  ],
  'settings/music': [{ title: 'settings.remoteMusic' }],
  'settings/subtitles': [{ title: 'settings.autoSubtitles' }, { title: 'settings.subtitleLangs' }],
  'settings/processing': [
    { title: 'settings.group.transcoding' },
    { title: 'optimize.group' },
    { title: 'optimize.auto' },
    { title: 'optimize.quality' },
    { title: 'optimize.keep' },
    { title: 'optimize.audio.title', also: ['optimize.audio.slim', 'optimize.audio.tracks'] },
    { title: 'optimize.when' },
    { title: 'optimize.pace.title', also: ['optimize.minSaving', 'optimize.freeFloor'] },
    { title: 'settings.trickplay', also: ['settings.trickplayGroup'] },
    { title: 'settings.trickplayBudget' },
    { title: 'settings.voclean.group' },
    { title: 'settings.voclean.recheck' },
    { title: 'settings.dialogue.group', also: ['settings.dialogue.speech'] },
  ],
  'settings/heavy': [{ title: 'settings.heavy.label' }],
  'settings/kindle': [{ title: 'settings.mail' }, { title: 'settings.tg.title' }],
  'settings/ai': [{ title: 'settings.ai.assistant' }, { title: 'settings.ai.models' }],
  'settings/accounts': [{ title: 'acct.admin.client' }],
  'settings/address': [{ title: 'settings.address' }],
  'settings/external': [{ title: 'ext.wikidata' }, { title: 'ext.imdb' }, { title: 'ext.lyrics' }, { title: 'ext.segments' }, { title: 'wt.admin.title', also: ['wt.admin.service'] }],
  processing: [
    { title: 'tasks.now.title', also: ['manage.search.kw.tasksNow'] },
    { title: 'manage.section.tasks' },
    { title: 'optimize.page.title', also: ['optimize.suggest.title', 'optimize.queue.title', 'optimize.suggest.group.held', 'optimize.suggest.group.tried'] },
    { title: 'manage.search.history' },
  ],
}

/** Where an inner setting opens, when it is not its section's own screen. */
const INNER_TO: Partial<Record<Key, string>> = {
  'settings.group.transcoding': '/manage/settings/processing/transcoding',
  'optimize.group': '/manage/settings/processing/compression',
  'optimize.auto': '/manage/settings/processing/compression',
  'optimize.quality': '/manage/settings/processing/compression',
  'optimize.keep': '/manage/settings/processing/compression',
  'optimize.audio.title': '/manage/settings/processing/compression',
  'optimize.when': '/manage/settings/processing/compression',
  'optimize.pace.title': '/manage/settings/processing/advanced',
  'settings.voclean.group': '/manage/settings/processing/cleaning',
  'settings.voclean.recheck': '/manage/settings/processing/cleaning',
  'settings.dialogue.group': '/manage/settings/processing/dialogue',
  'optimize.page.title': '/manage/processing/compression',
  'manage.search.history': '/manage/processing/compression/history',
}

/** The profile's own settings (ProfileSettings.tsx, «Мои настройки»): where each is. */
const MINE: { title: Key; to: string; also?: Key[] }[] = [
  { title: 'common.uiLanguage', to: '/settings' },
  { title: 'prefs.watching', to: '/settings' },
  { title: 'prefs.playback', to: '/settings' },
  { title: 'prefs.favoritesFirst', to: '/settings' },
  { title: 'comp.profile.hideProgress', to: '/settings', also: ['prefs.hideProgress.hint'] },
  { title: 'prefs.dataSaver', to: '/settings', also: ['prefs.dataSaver.hint'] },
  { title: 'prefs.notify', to: '/settings' },
  { title: 'prefs.books', to: '/settings' },
  { title: 'prefs.apps', to: '/settings' },
  { title: 'prefs.appPassword', to: '/settings', also: ['prefs.appPassword.hint'] },
  { title: 'prefs.devices', to: '/settings' },
  { title: 'prefs.about', to: '/settings' },
  { title: 'acct.section', to: '/settings/accounts' },
  { title: 'apikeys.title', to: '/settings/api-keys' },
]

const href = (to: string) => (to.startsWith('/') ? to : `/manage/${to}`)

/** The index: the profile's own settings, then each section and what is inside it. */
export function buildSettingsIndex(t: TFunction, opts: { userName: string; sections: SearchSection[]; tiles: SearchTile[]; groupTitle: (group: string) => string }): SettingsEntry[] {
  const out: SettingsEntry[] = []
  const mine = t('manage.part.mine')
  out.push({ id: '/settings', to: '/settings', title: opts.userName, crumbs: [mine], also: t('manage.search.kw.profile'), glyph: 'person', tint: 'gray' })
  for (const m of MINE) {
    out.push({ id: `/settings#${m.title}`, to: m.to, title: t(m.title), crumbs: [mine], also: (m.also ?? []).map((k) => t(k)).join(' '), glyph: 'person', tint: 'gray' })
  }
  for (const s of opts.sections) {
    const group = opts.groupTitle(s.group)
    const title = t(s.label)
    const kw = KEYWORDS[s.to] ?? []
    out.push({ id: href(s.to), to: href(s.to), title, crumbs: [group], also: [kw].flat().map((k) => t(k)).join(' '), glyph: s.glyph, tint: s.tint })
    for (const inner of INNER[s.to] ?? []) {
      const to = INNER_TO[inner.title] ?? href(s.to)
      out.push({ id: `${href(s.to)}#${inner.title}`, to, title: t(inner.title), crumbs: [group, title], also: (inner.also ?? []).map((k) => t(k)).join(' '), glyph: s.glyph, tint: s.tint })
    }
  }
  for (const tile of opts.tiles) {
    out.push({ id: tile.to, to: tile.to, title: tile.label, crumbs: [opts.groupTitle(tile.group)], also: '', glyph: tile.glyph, tint: tile.tint })
  }
  return out
}

/** Lower case, «ё» as «е», punctuation as spaces: what a query and a name are compared in. */
export function fold(s: string): string {
  return s
    .toLocaleLowerCase()
    .replace(/ё/g, 'е')
    .replace(/[^\p{L}\p{N}]+/gu, ' ')
    .trim()
}

/** How well a folded text answers the folded query's words: 0 is not at all. */
function score(words: string[], text: string): number {
  if (!text) return 0
  const own = text.split(' ')
  let sum = 0
  for (const w of words) {
    if (own.some((o) => o === w)) sum += 3
    else if (own.some((o) => o.startsWith(w))) sum += 2
    else if (w.length >= 3 && text.includes(w)) sum += 1
    else return 0
  }
  return sum
}

/**
 * The entries that answer a query, best first: a name that answers it before
 * words that only describe it, a section before a setting inside it, the
 * index's order between equals. Every word of the query has to be found.
 */
export function searchSettings(index: SettingsEntry[], query: string): SettingsEntry[] {
  const words = fold(query).split(' ').filter(Boolean)
  if (!words.length) return []
  const found: { e: SettingsEntry; rank: number; at: number }[] = []
  index.forEach((e, at) => {
    const title = fold(e.title)
    const byTitle = score(words, title)
    const byAll = byTitle ? 0 : score(words, fold(`${e.title} ${e.crumbs.join(' ')} ${e.also}`))
    if (!byTitle && !byAll) return
    const starts = title.startsWith(words.join(' ')) ? 4 : 0
    const rank = byTitle ? 100 + byTitle * 10 + starts - e.crumbs.length : byAll - e.crumbs.length
    found.push({ e, rank, at })
  })
  found.sort((a, b) => b.rank - a.rank || a.at - b.at)
  // one row per screen and name (a profile setting and its screen may share a name)
  const seen = new Set<string>()
  return found
    .map((f) => f.e)
    .filter((e) => {
      const k = `${e.to}|${e.title}`
      if (seen.has(k)) return false
      seen.add(k)
      return true
    })
}
