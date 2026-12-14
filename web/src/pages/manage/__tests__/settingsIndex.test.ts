// «Настройки»' search: the index of the sections and the settings inside
// them, and what a query finds in it.
import { describe, expect, it } from 'vitest'
import { t } from '../../../i18n'
import { MANAGE_SECTIONS } from '../Manage'
import { buildSettingsIndex, fold, searchSettings } from '../settingsIndex'

const groups: Record<string, string> = { family: 'Семья', library: 'Медиатека', playback: 'Воспроизведение', server: 'Система', addons: 'Расширения' }
const index = () =>
  buildSettingsIndex(t, {
    userName: 'Папа',
    sections: MANAGE_SECTIONS,
    tiles: [{ to: '/addons/airplay/speakers', label: 'Колонки дома', glyph: 'speaker', tint: 'gray', group: 'playback' }],
    groupTitle: (g) => groups[g] ?? g,
  })

describe('settings search', () => {
  it('folds case, «ё» and punctuation', () => {
    expect(fold('  Тяжёлые-ЗАДАЧИ! ')).toBe('тяжелые задачи')
  })

  it('an empty query finds nothing', () => {
    expect(searchSettings(index(), '   ')).toEqual([])
  })

  it('finds a section by its name, with the way to it', () => {
    const [first] = searchSettings(index(), 'обработ')
    expect(first).toMatchObject({ title: 'Обработка', to: '/manage/settings/processing', crumbs: ['Система'] })
  })

  it('finds a setting inside a screen and opens that screen', () => {
    const found = searchSettings(index(), 'качество вне')
    expect(found[0]).toMatchObject({ title: 'Качество вне дома', to: '/manage/settings/watching', crumbs: ['Воспроизведение', 'Просмотр'] })
  })

  it('finds a section by the words people also call it, after the names that answer', () => {
    const found = searchSettings(index(), 'видеокарта')
    expect(found.map((e) => e.title)).toContain('Обработка')
    // a name that answers comes before one only its words describe
    const quality = searchSettings(index(), 'качество')
    expect(quality[0]!.title).toMatch(/^Качество/)
    expect(quality.findIndex((e) => e.title === 'Музыка')).toBeGreaterThan(0)
  })

  it('finds the audio rule of the compression by its rows («тяжёлый звук»)', () => {
    const found = searchSettings(index(), 'тяжелый звук')
    expect(found[0]).toMatchObject({ title: 'Звук видео', to: '/manage/settings/processing' })
  })

  it('every word of the query has to be found', () => {
    expect(searchSettings(index(), 'качество zzzz')).toEqual([])
  })

  it('finds the profile\'s own settings and an addon\'s tile', () => {
    expect(searchSettings(index(), 'уведомления')[0]).toMatchObject({ to: '/settings', crumbs: ['Мои настройки'] })
    expect(searchSettings(index(), 'колонки')[0]).toMatchObject({ title: 'Колонки дома', to: '/addons/airplay/speakers', crumbs: ['Воспроизведение'] })
  })

  it('a page that is not a row of the list is found too (Compression History)', () => {
    expect(searchSettings(index(), 'история сжатия')[0]).toMatchObject({ to: '/manage/optimize' })
  })

  it('finds «Задачи» by what runs now: jobs, transcoding, downloads, progress', () => {
    for (const q of ['jobs', 'перекодирование', 'скачивания', 'прогресс', 'задачи']) {
      expect(searchSettings(index(), q).map((e) => e.to), q).toContain('/manage/tasks')
    }
    expect(searchSettings(index(), 'сейчас')[0]).toMatchObject({ title: 'Сейчас', to: '/manage/tasks', crumbs: ['Система', 'Задачи'] })
  })
})
