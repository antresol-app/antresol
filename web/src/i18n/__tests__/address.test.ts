// The app speaks to everyone, a kid too, as «вы»: one page must not switch to «ты».
import { describe, expect, it } from 'vitest'
import { ru } from '../ru'

const TY = /(?<![а-яё])(ты|тебя|тебе|тобой|тобою|тво(?:й|я|ё|е|и|его|ей|ему|ём|ем|им|ими|их|ю|ею)|ищи|найди|нажми|попробуй|подожди|попроси)(?![а-яё])/i

describe('the Russian catalog', () => {
  it('addresses the reader as «вы»', () => {
    const found = Object.entries(ru).filter(([, v]) => TY.test(typeof v === 'string' ? v : Object.values(v).join(' ')))
    expect(found.map(([k]) => k)).toEqual([])
  })
})
