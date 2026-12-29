// The app speaks to everyone, a kid too, as «вы»: one page must not switch to «ты».
import { describe, expect, it } from 'vitest'
import { ru } from '../ru'

const TY = /(?<![а-яё])(ты|тебя|тебе|твой|твоя|твоё|твои|ищи|найди|нажми|попробуй|подожди|попроси)(?![а-яё])/i

describe('the Russian catalog', () => {
  it('addresses the reader as «вы»', () => {
    const found = Object.entries(ru).filter(([, v]) => TY.test(typeof v === 'string' ? v : Object.values(v).join(' ')))
    expect(found.map(([k]) => k)).toEqual([])
  })
})
