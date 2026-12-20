// The film/voices balance: the same anchor points on every platform.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import {
  BALANCE_DEFAULT,
  BALANCE_KEY,
  duckGain,
  elementDuckGain,
  elementVoiceVolume,
  loadBalance,
  saveBalance,
  selfDuckGain,
  voiceGain,
} from '../balance'

const lin = (db: number) => 10 ** (db / 20)

describe('balance functions', () => {
  // the web plays a voice through its media element (so Chrome cancels its echo): no gain above 1 there, and what the
  // voice cannot gain the film loses while somebody speaks, so the voice stands as far above the film as elsewhere
  it('onTheWebTheVoiceStopsAtFullVolumeAndTheFilmGoesDownByTheRest', () => {
    expect(elementVoiceVolume(0)).toBeCloseTo(lin(-2), 9)
    expect(elementVoiceVolume(1 / 6)).toBeCloseTo(1, 9)
    expect(elementVoiceVolume(0.5)).toBe(1)
    expect(elementVoiceVolume(1)).toBe(1)
    expect(elementDuckGain(0)).toBeCloseTo(duckGain(0), 9)
    expect(elementDuckGain(0.5)).toBeCloseTo(lin(-24), 9)
    expect(elementDuckGain(1)).toBeCloseTo(lin(-44), 9)
    for (const b of [0, 0.2, 0.5, 0.9, 1])
      expect(elementVoiceVolume(b) / elementDuckGain(b)).toBeCloseTo(voiceGain(b) / duckGain(b), 6)
  })

  it('voiceGainIsMinus2At0Plus4At05AndPlus10At1Db', () => {
    expect(voiceGain(0)).toBeCloseTo(lin(-2), 9)
    expect(voiceGain(0.5)).toBeCloseTo(lin(4), 9)
    expect(voiceGain(0.5)).toBeCloseTo(1.585, 3)
    expect(voiceGain(1)).toBeCloseTo(lin(10), 9)
  })
  it('duckGainIsMinus6At0Minus20At05AndMinus34At1Db', () => {
    expect(duckGain(0)).toBeCloseTo(0.5, 2)
    expect(duckGain(0)).toBeCloseTo(lin(-6), 9)
    expect(duckGain(0.5)).toBeCloseTo(0.1, 9)
    expect(duckGain(1)).toBeCloseTo(lin(-34), 9)
  })
  it('selfDuckGainIsHalfTheDecibelsOfDuckGain', () => {
    expect(selfDuckGain(0)).toBeCloseTo(lin(-3), 9)
    expect(selfDuckGain(0.5)).toBeCloseTo(0.316, 3)
    expect(selfDuckGain(0.5)).toBeCloseTo(lin(-10), 9)
    expect(selfDuckGain(1)).toBeCloseTo(lin(-17), 9)
    for (const b of [0, 0.3, 0.5, 1]) expect(selfDuckGain(b)).toBeCloseTo(Math.sqrt(duckGain(b)), 9)
  })
  it('theMoreTheVoicesTheLouderTheyAreAndTheQuieterTheFilm', () => {
    expect(voiceGain(0.8)).toBeGreaterThan(voiceGain(0.2))
    expect(duckGain(0.8)).toBeLessThan(duckGain(0.2))
  })
  it('aValueOutsideTheRangeIsHeldAtItsEnd', () => {
    expect(voiceGain(-3)).toBe(voiceGain(0))
    expect(duckGain(7)).toBe(duckGain(1))
    expect(voiceGain(NaN)).toBe(voiceGain(BALANCE_DEFAULT))
  })
})

describe('the stored balance', () => {
  beforeEach(() => localStorage.clear())
  afterEach(() => localStorage.clear())

  it('isTheMiddleWhenNothingIsStored', () => {
    expect(loadBalance()).toBe(0.5)
  })
  it('isKeptUnderTogetherBalanceOnThisDevice', () => {
    saveBalance(0.8)
    expect(BALANCE_KEY).toBe('together.balance')
    expect(localStorage.getItem('together.balance')).toBe('0.8')
    expect(loadBalance()).toBe(0.8)
  })
  it('ignoresAStoredValueThatIsNotAPartOfTheRange', () => {
    for (const bad of ['loud', '2', '-1', '']) {
      localStorage.setItem(BALANCE_KEY, bad)
      expect(loadBalance()).toBe(0.5)
    }
  })
})
