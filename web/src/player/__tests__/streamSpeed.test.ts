import { beforeEach, describe, expect, it } from 'vitest'
import { followSpeed, speedConfig, startSpeed } from '../streamSpeed'

const KEY = 'antresol.stream.speed'
const keep = (bps: unknown, at: unknown = Date.now()) => localStorage.setItem(KEY, JSON.stringify({ bps, at }))
beforeEach(() => localStorage.clear())

describe('startSpeed', () => {
  it('is the kept speed with caution, within bounds', () => {
    expect(startSpeed()).toBeUndefined()
    keep(20e6)
    expect(startSpeed()).toBeCloseTo(14e6)
    keep(900e6)
    expect(startSpeed()).toBe(40e6)
    keep(400e3) // no more than hls.js supposes itself
    expect(startSpeed()).toBeUndefined()
  })
  it('forgets after a day and survives rubbish', () => {
    keep(20e6, Date.now() - 25 * 3600_000)
    expect(startSpeed()).toBeUndefined()
    keep('20')
    expect(startSpeed()).toBeUndefined()
    localStorage.setItem(KEY, 'null')
    expect(startSpeed()).toBeUndefined()
  })
  it('leaves the options alone when not known', () => expect(speedConfig(undefined)).toEqual({}))
})

function fake() {
  let on: (e: unknown, d: unknown) => void = () => {}
  const hls = { levels: [{ bitrate: 3e6 }, { bitrate: 16e6 }], bandwidthEstimate: 0, loadLevel: -1, on: (_: string, f: typeof on) => (on = f) }
  const load = (level: number, bps: number, type = 'main') => {
    hls.bandwidthEstimate = bps
    on('', { frag: { type, level } })
    return hls.loadLevel
  }
  return { hls, load }
}
const Events = { FRAG_LOADED: 'fragLoaded' } as never

describe('followSpeed', () => {
  it('holds the first quality for one fragment, then lets go', () => {
    const { hls, load } = fake()
    followSpeed(hls as never, Events, true)
    expect(load(0, 1e6, 'audio')).toBe(-1)
    expect(load(1, 15e6)).toBe(1)
    expect(load(1, 60e6)).toBe(-1)
    expect(startSpeed()).toBe(40e6)
  })
  it('lets go at once on a slower connection', () => {
    const { hls, load } = fake()
    followSpeed(hls as never, Events, true)
    expect(load(1, 5e6)).toBe(-1)
  })
  it('only measures when it began without a kept speed', () => {
    const { hls, load } = fake()
    followSpeed(hls as never, Events, false)
    load(0, 5e6)
    expect(localStorage.getItem(KEY)).toBeNull() // one short fragment says little
    load(0, 20e6)
    expect(hls.loadLevel).toBe(-1)
    expect(startSpeed()).toBeCloseTo(14e6)
  })
})
