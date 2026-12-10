// «Экономия трафика» (player/dataSaver.ts): a per-device switch that caps
// what the web asks the server for at 480p / 2 Мбит/с.
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import type { Quality } from '../../api/types'
import { effectiveQuality, isDataSaverOn, setDataSaver, useDataSaver, withDataSaver } from '../dataSaver'

describe('effectiveQuality', () => {
  const all: Quality[] = ['auto', 'original', '1080', '720', '480']

  it('is what the menu chose while the saver is off', () => {
    for (const q of all) expect(effectiveQuality(q, false)).toBe(q)
  })

  it('is 480p for every choice while the saver is on', () => {
    for (const q of all) expect(effectiveQuality(q, true)).toBe('480')
  })

  it('reads the stored switch when not told', () => {
    localStorage.clear()
    expect(effectiveQuality('1080')).toBe('1080')
    setDataSaver(true)
    expect(effectiveQuality('1080')).toBe('480')
    setDataSaver(false)
    expect(effectiveQuality('auto')).toBe('auto')
  })
})

describe('withDataSaver', () => {
  const caps = { videoCodecs: ['h264'], audioCodecs: ['aac'], containers: ['mp4'] }

  it('leaves the caps alone while off', () => {
    expect(withDataSaver(caps, false)).toBe(caps)
  })

  it('adds 480p and 2 Мбит/с while on, keeping the codecs', () => {
    expect(withDataSaver(caps, true)).toEqual({ ...caps, maxHeight: 480, maxBitrate: 2_000_000 })
  })

  it('keeps a lower cap of the browser itself', () => {
    expect(withDataSaver({ ...caps, maxHeight: 360, maxBitrate: 1_000_000 }, true)).toMatchObject({ maxHeight: 360, maxBitrate: 1_000_000 })
    expect(withDataSaver({ ...caps, maxHeight: 2160, maxBitrate: 40_000_000 }, true)).toMatchObject({ maxHeight: 480, maxBitrate: 2_000_000 })
  })
})

describe('the switch', () => {
  beforeEach(() => localStorage.clear())

  it('is off by default and stored as "1" in vault.player.dataSaver', () => {
    expect(isDataSaverOn()).toBe(false)
    setDataSaver(true)
    expect(localStorage.getItem('vault.player.dataSaver')).toBe('1')
    expect(isDataSaverOn()).toBe(true)
    setDataSaver(false)
    expect(localStorage.getItem('vault.player.dataSaver')).toBeNull()
    expect(isDataSaverOn()).toBe(false)
  })

  it('reads off when storage throws, and does not throw writing to it', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    expect(isDataSaverOn()).toBe(false)
    expect(() => setDataSaver(true)).not.toThrow()
    vi.restoreAllMocks()
  })

  it('re-renders its readers, here and from another tab', () => {
    const { result } = renderHook(() => useDataSaver())
    expect(result.current).toBe(false)
    act(() => setDataSaver(true))
    expect(result.current).toBe(true)
    // another tab switched it off
    localStorage.removeItem('vault.player.dataSaver')
    act(() => {
      window.dispatchEvent(new StorageEvent('storage', { key: 'vault.player.dataSaver' }))
    })
    expect(result.current).toBe(false)
  })
})
