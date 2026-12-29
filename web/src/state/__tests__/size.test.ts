import { describe, expect, it } from 'vitest'
import { formatSize as inFiles } from '../../pages/files/model'
import { formatSize } from '../format'

describe('a size', () => {
  it('is counted in decimal units, so a disk reads the same on every screen', () => {
    expect(formatSize(245_100_000_000)).toBe('245 ГБ')
    expect(formatSize(26_700_000_000)).toBe('26,7 ГБ')
    expect(formatSize(999_999)).toBe('1 МБ')
    expect(formatSize(4_000)).toBe('4 КБ')
    expect(formatSize(0)).toBe('0 Б')
    for (const n of [600, 26_700_000_000, 1_230_000_000_000]) expect(inFiles(n)).toBe(formatSize(n))
  })
})
