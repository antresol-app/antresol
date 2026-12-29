// One thing, one name: the library is «медиатека» and its musicians are «артисты».
import { describe, expect, it } from 'vitest'
import { ru } from '../ru'

describe('the Russian catalog’s names', () => {
  it.each([/(?<!ONNX Runtime )(?<![а-яё])библиотек[аеуио]?(?![а-яё])(?! ONNX)/i, /исполнител/i])('has no %s', (other) => {
    const found = Object.entries(ru).filter(([, v]) => other.test(typeof v === 'string' ? v : Object.values(v).join(' ')))
    expect(found.map(([k]) => k)).toEqual([])
  })
})
