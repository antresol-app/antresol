import { describe, expect, it } from 'vitest'
import type { Episode } from '../../api/types'
import { setLanguagePref } from '../../i18n'
import { togetherLine } from '../itemLine'

const ep = (over: Partial<Episode> = {}) => ({ id: 9, seasonNo: 1, episodeNo: 5, title: 'Хорошая жизнь', ...over }) as Episode

describe('togetherLine', () => {
  it('namesAMovieByItsTitle', () => {
    expect(togetherLine({ kind: 'movie', title: 'Начало', subtitle: 'Фантастика' })).toBe('Начало')
  })

  it('putsTheEpisodeFirstAndTheSeriesLast', () => {
    expect(togetherLine({ kind: 'series', title: 'Миллиарды', subtitle: 'Драма' }, ep())).toBe('С1, Э5 · Хорошая жизнь · Миллиарды')
  })

  it('takesTheSeriesOfASeasonPageFromItsSubtitle', () => {
    expect(togetherLine({ kind: 'season', title: 'Сезон 1', subtitle: 'Миллиарды' }, ep())).toBe('С1, Э5 · Хорошая жизнь · Миллиарды')
  })

  it('theSeriesTheCallerNamesWins', () => {
    expect(togetherLine({ kind: 'episode', title: 'Хорошая жизнь', subtitle: 'Миллиарды · Сезон 1, серия 5' }, ep(), 'Billions')).toBe('С1, Э5 · Хорошая жизнь · Billions')
  })

  it('anEpisodePageWithoutTheSeriesUsesItsCardSubtitle', () => {
    expect(togetherLine({ kind: 'episode', title: 'Хорошая жизнь', subtitle: 'Миллиарды · Сезон 1, серия 5' })).toBe('Сезон 1, серия 5 · Хорошая жизнь · Миллиарды')
  })

  it('speaksEnglishInEnglish', () => {
    setLanguagePref('en')
    expect(togetherLine({ kind: 'series', title: 'Billions', subtitle: 'Drama' }, ep({ title: 'The Good Life' }))).toBe('S1, E5 · The Good Life · Billions')
  })

  it('namesAnEpisodeWithoutATitleByItsNumber', () => {
    expect(togetherLine({ kind: 'series', title: 'Миллиарды', subtitle: '' }, ep({ title: 'Серия 5' }))).toBe('С1, Э5 · Серия 5 · Миллиарды')
  })
})
