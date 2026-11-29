// The totals line counts only space that is or will be free: a 10 GB file
// squeezed to 5 GB, original still kept, has freed nothing yet.
import { describe, expect, it } from 'vitest'
import type { OptimizeTotals } from '../../../api/optimize'
import { t } from '../../../i18n'
import { totalsLine } from '../format'

const GB = 2 ** 30
const totals = (patch: Partial<OptimizeTotals>): OptimizeTotals => ({ freed: 0, pendingOriginals: 0, pendingSaving: 0, nextPurge: null, queued: 0, ...patch })

describe('totalsLine', () => {
  const line = (o: Partial<OptimizeTotals>) => totalsLine(totals(o), t)

  it('10 GB → 5 GB with the original kept: nothing freed, 5 GB to come, never 15', () => {
    const text = line({ pendingOriginals: 10 * GB, pendingSaving: 5 * GB, nextPurge: '2026-12-05T12:00:00Z' })
    expect(text).toBe('Ещё 5,0 ГБ освободится 5 декабря')
    expect(text).not.toMatch(/10|15/)
  })

  it('once the original is gone the saving is freed', () => {
    expect(line({ freed: 5 * GB })).toBe('Освобождено 5,0 ГБ')
  })

  it('a mix of both', () => {
    expect(line({ freed: 5 * GB, pendingOriginals: 10 * GB, pendingSaving: 5 * GB, nextPurge: '2026-12-05T12:00:00Z' })).toBe('Освобождено 5,0 ГБ · ещё 5,0 ГБ освободится 5 декабря')
  })

  it('nothing at all', () => {
    expect(line({})).toBe('Пока ничего не сжато')
  })
})
