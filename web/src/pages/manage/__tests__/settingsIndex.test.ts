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
    const found = searchSettings(index(), 'обработ')
    expect(found[0]).toMatchObject({ title: 'Обработка медиатеки', to: '/manage/processing', crumbs: ['Медиатека'] })
    expect(found[1]).toMatchObject({ title: 'Обработка', to: '/manage/settings/processing', crumbs: ['Система'] })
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

  it('finds the audio rule of the compression by its rows («звуковые дорожки»), on the compression’s page', () => {
    const found = searchSettings(index(), 'звуковые дорожки')
    expect(found[0]).toMatchObject({ title: 'Звук', to: '/manage/settings/processing/compression' })
  })

  it('every word of the query has to be found', () => {
    expect(searchSettings(index(), 'качество zzzz')).toEqual([])
  })

  it('finds the profile\'s own settings and an addon\'s tile', () => {
    expect(searchSettings(index(), 'уведомления')[0]).toMatchObject({ to: '/settings', crumbs: ['Мои настройки'] })
    expect(searchSettings(index(), 'колонки')[0]).toMatchObject({ title: 'Колонки дома', to: '/addons/airplay/speakers', crumbs: ['Воспроизведение'] })
  })

  it('a page that is not a row of the list is found too (Compression, Compression History)', () => {
    expect(searchSettings(index(), 'история сжатия')[0]).toMatchObject({ to: '/manage/processing/compression/history' })
    expect(searchSettings(index(), 'сжатие')[0]).toMatchObject({ title: 'Сжатие', to: '/manage/processing/compression', crumbs: ['Медиатека', 'Обработка медиатеки'] })
  })

  it('finds «Обработка медиатеки» by what runs now and by the tasks: jobs, transcoding, downloads, progress, compression', () => {
    for (const q of ['jobs', 'перекодирование', 'скачивания', 'прогресс', 'задачи', 'фоновые', 'сжатие']) {
      expect(searchSettings(index(), q).map((e) => e.to), q).toContain('/manage/processing')
    }
    expect(searchSettings(index(), 'сейчас')[0]).toMatchObject({ title: 'Сейчас', to: '/manage/processing', crumbs: ['Медиатека', 'Обработка медиатеки'] })
  })
})
