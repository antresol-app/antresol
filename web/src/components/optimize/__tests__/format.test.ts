// The totals line counts only space that is or will be free: a 10 GB file
// squeezed to 5 GB, original still kept, has freed nothing yet.
import { describe, expect, it } from 'vitest'
import type { OptimizeDiskSavings, OptimizeTotals } from '../../../api/optimize'
import { t } from '../../../i18n'
import { bitrateText, codecName, diskFigures, skipGroups, totalsLine } from '../format'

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

describe('skipGroups', () => {
  it('puts the codes in the groups a person can act on, others last, empty ones out', () => {
    const groups = skipGroups({ addon: 2, hardlink: 5, conforms: 9, dolby_vision: 1, interlaced: 2, missing: 1, zzz: 3, not_worth: 0 })
    expect(groups.map((g) => [g.id, g.count])).toEqual([['held', 7], ['efficient', 9], ['unsupported', 3], ['other', 4]])
    expect(groups[0]?.codes).toEqual([['addon', 2], ['hardlink', 5]])
    expect(groups[3]?.codes).toEqual([['missing', 1], ['zzz', 3]])
  })

  it('has no groups for nothing left out', () => {
    expect(skipGroups({})).toEqual([])
  })
})

describe('codecName and bitrateText', () => {
  it('names codecs as people write them', () => {
    expect(codecName('h264')).toBe('H.264')
    expect(codecName('mpeg2video')).toBe('MPEG-2')
    expect(codecName('pcm_s16le')).toBe('PCM')
    expect(codecName('someth')).toBe('SOMETH')
    expect(codecName('')).toBe('')
  })

  it('writes a bit rate in Mbit/s or kbit/s, nothing for an unknown one', () => {
    expect(bitrateText(11_300_000, t)).toBe('11,3 Мбит/с')
    expect(bitrateText(900_000, t)).toBe('900 кбит/с')
    expect(bitrateText(0, t)).toBe('')
  })
})

describe('diskFigures', () => {
  const disk = (patch: Partial<OptimizeDiskSavings>): OptimizeDiskSavings => ({ roots: [], total: 1000, used: 600, free: 400, saved: 0, ...patch })

  it('used, saved and the rest add up to the disk', () => {
    expect(diskFigures(disk({ saved: 160 }))).toEqual({ used: 600, free: 400, saved: 160, rest: 240, capped: false, now: 60, without: 76 })
  })

  it('a saving that fills the disk exactly is not cut', () => {
    expect(diskFigures(disk({ saved: 400 }))).toEqual({ used: 600, free: 400, saved: 400, rest: 0, capped: false, now: 60, without: 100 })
  })

  it('a saving past the room is cut to it; the percent without compression still says how far over', () => {
    expect(diskFigures(disk({ saved: 700 }))).toEqual({ used: 600, free: 400, saved: 400, rest: 0, capped: true, now: 60, without: 130 })
  })

  it('no saving, a disk of no size and numbers that make no sense', () => {
    expect(diskFigures(disk({ saved: 0 })).capped).toBe(false)
    expect(diskFigures(disk({ total: 0, used: 0, saved: 5 }))).toEqual({ used: 0, free: 0, saved: 0, rest: 0, capped: true, now: 0, without: 0 })
    expect(diskFigures(disk({ used: 1500, saved: -5 }))).toEqual({ used: 1000, free: 0, saved: 0, rest: 0, capped: false, now: 100, without: 100 })
  })
})
