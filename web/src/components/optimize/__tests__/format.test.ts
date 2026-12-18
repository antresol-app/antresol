// The totals line counts only space that is or will be free: a 10 GB file
// squeezed to 5 GB, original still kept, has freed nothing yet.
import { afterEach, describe, expect, it } from 'vitest'
import type { OptimizeDiskSavings, OptimizeJobQuality, OptimizeTotals } from '../../../api/optimize'
import { setLanguagePref, t, translate } from '../../../i18n'
import { ru } from '../../../i18n/ru'
import { en } from '../../../i18n/en'
import { bitrateText, codecName, diskFigures, qualityLine, sizesShort, skipGroups, totalsLine } from '../format'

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

describe('qualityLine', () => {
  const quality = (patch: Partial<OptimizeJobQuality> = {}): OptimizeJobQuality => ({
    tier: 'balanced', mode: 'icq', value: 24, ssim: 0.9913, worstSsim: 0.9861, worstAtMs: 1_750_000, worstP5: 0.97, worstLift: 0.96, xpsnr: 41.5, vmaf: 95.2, windows: 5, ...patch,
  })
  afterEach(() => setLanguagePref('system'))

  it('says the likeness and the worst scene in Russian: SSIM × 100, one decimal, a no-break space before %, the scene at m:ss', () => {
    expect(qualityLine(quality(), t)).toBe('сходство 99,1\u00a0% · худшее 98,6\u00a0% на 29:10')
  })

  it('says it in English with a decimal point and no space before the percent sign', () => {
    setLanguagePref('en')
    expect(qualityLine(quality(), t)).toBe('likeness 99.1% · worst 98.6% at 29:10')
  })

  it('keeps one decimal where the value is round, and counts hours from an hour in', () => {
    expect(qualityLine(quality({ ssim: 0.99, worstSsim: 0.985, worstAtMs: 3_725_000 }), t)).toBe('сходство 99,0\u00a0% · худшее 98,5\u00a0% на 1:02:05')
    expect(qualityLine(quality({ worstAtMs: 0 }), t)).toBe('сходство 99,1\u00a0% · худшее 98,6\u00a0% на 0:00')
    expect(qualityLine(quality({ worstAtMs: 3_599_000 }), t)).toMatch(/на 59:59$/)
  })

  it('cuts the figure down instead of rounding it: just under a floor never reads as the floor', () => {
    expect(qualityLine(quality({ worstSsim: 0.98496 }), t)).toContain('худшее 98,4\u00a0%')
    expect(qualityLine(quality({ ssim: 0.97999 }), t)).toContain('сходство 97,9\u00a0%')
    // the floors themselves stay what they are, whichever way the double falls
    for (const [ssim, shown] of [[0.985, '98,5'], [0.98, '98,0'], [0.97, '97,0'], [0.975, '97,5']] as const) expect(qualityLine(quality({ ssim }), t)).toContain(`сходство ${shown}\u00a0%`)
    setLanguagePref('en')
    expect(qualityLine(quality({ worstSsim: 0.98496 }), t)).toContain('worst 98.4%')
  })

  it('says nothing for a job that was not measured', () => {
    expect(qualityLine(undefined, t)).toBe('')
    expect(qualityLine(null, t)).toBe('')
    expect(qualityLine(quality({ ssim: 0, worstSsim: 0, windows: 0 }), t)).toBe('')
  })

  it('has its words and the quality hints in both languages', () => {
    for (const key of ['optimize.history.likeness', 'optimize.quality.high.hint', 'optimize.quality.balanced.hint', 'optimize.quality.compact.hint'] as const) {
      expect(ru[key], key).toBeTruthy()
      expect(en[key], key).toBeTruthy()
    }
    expect(translate('ru', 'optimize.quality.high.hint')).toBe('Сходство с исходником в среднем не ниже 98,5\u00a0%, в каждой проверенной сцене не ниже 98\u00a0%')
    expect(translate('en', 'optimize.quality.compact.hint')).toBe('Likeness to the source at least 97% on average and 96.5% in every checked scene')
    expect(translate('ru', 'optimize.skip.quality_unreachable')).toBe('Качество упало бы при любой допустимой настройке')
    expect(translate('en', 'optimize.skip.quality_unreachable')).toBe('The quality would drop at every allowed setting')
  })
})

describe('sizesShort', () => {
  it('writes the unit once when both sizes share it, both when they differ, the size alone with no estimate', () => {
    expect(sizesShort(10.5 * GB, 1.9 * GB, t)).toBe('10,5 → ≈1,9 ГБ')
    expect(sizesShort(1.2 * GB, 900 * 2 ** 20, t)).toBe('1,2 ГБ → ≈900 МБ')
    expect(sizesShort(4 * GB, 0, t)).toBe('4,0 ГБ')
  })
})
