// The film's volume while somebody speaks: −12 dB for another member, −6 dB for this device's own voice.
import { beforeEach, describe, expect, it } from 'vitest'
import { DUCK_ATTACK_MS, DUCK_GAIN, DUCK_HOLD_MS, DUCK_LEVEL_THRESHOLD, DUCK_RELEASE_MS, DUCK_SELF_GAIN, DUCK_SILENCE_MS, Ducker } from '../ducking'

const FULL = 1.0
const DUCKED = 0.251

let applied: number[]
let ducker: Ducker
beforeEach(() => {
  applied = []
  ducker = new Ducker((g) => applied.push(g))
})

const gainAt = (nowMs: number) => {
  ducker.tick(nowMs)
  return ducker.gain
}
/** Readings every 50 ms from `from` to `to` (inclusive), the way a level meter feeds it. */
const speak = (level: number, from: number, to: number, who: 'remote' | 'self' = 'remote') => {
  for (let t = from; t <= to; t += 50) who === 'remote' ? ducker.remoteLevel(level, t) : ducker.selfLevel(level, t)
}

describe('Ducker', () => {
  it('theFilmStartsAtFullGainAndNothingIsApplied', () => {
    ducker.tick(0)
    ducker.tick(5_000)
    expect(ducker.gain).toBe(FULL)
    expect(applied).toEqual([])
  })
  it('anotherMembersSpeechDucksTheFilmTo251InOneHundredFiftyMs', () => {
    ducker.remoteLevel(0.5, 0)
    expect(Math.abs(gainAt(75) - 0.6255)).toBeLessThan(1e-3)
    expect(gainAt(150)).toBeCloseTo(DUCKED, 9)
    expect(applied.at(-1)).toBeCloseTo(DUCKED, 9)
  })
  it('theGainStaysDuckedWhileTheSpeechGoesOn', () => {
    speak(0.3, 0, 1_000)
    expect(gainAt(1_000)).toBeCloseTo(DUCKED, 9)
    expect(gainAt(1_150)).toBeCloseTo(DUCKED, 9)
  })
  it('aLevelUnderTheThresholdIsNotSpeech', () => {
    ducker.remoteLevel(0.039, 0)
    expect(gainAt(500)).toBe(FULL)
    expect(applied).toEqual([])
  })
  it('aLevelAtTheThresholdIsSpeech', () => {
    ducker.remoteLevel(0.04, 0)
    expect(gainAt(150)).toBeCloseTo(DUCKED, 9)
  })
  it('theFilmComesBackOverSixHundredMsAfterEightHundredMsOfSilence', () => {
    // The last loud reading at 500; speech is held to 700; 800 ms of silence to 1500; full again at 2100.
    speak(0.5, 0, 500)
    expect(gainAt(1_499)).toBeCloseTo(DUCKED, 9)
    expect(gainAt(1_800)).toBeCloseTo(DUCKED + (1 - DUCKED) * 0.5, 9)
    expect(gainAt(2_100)).toBeCloseTo(FULL, 9)
    expect(gainAt(5_000)).toBe(FULL)
    expect(applied.at(-1)).toBe(FULL)
  })
  it('aGapShorterThanTheSilenceDoesNotLetTheFilmBack', () => {
    ducker.remoteLevel(0.5, 0)
    expect(gainAt(900)).toBeCloseTo(DUCKED, 9)
    ducker.remoteLevel(0.5, 900)
    expect(gainAt(1_700)).toBeCloseTo(DUCKED, 9)
    // Only the fall was ever applied, never a rise.
    expect(applied).toHaveLength(1)
  })
  it('theAttackIsALineFromWhereTheGainIs', () => {
    ducker.remoteLevel(0.5, 0)
    expect(gainAt(100)).toBeCloseTo(1 - (0.749 * 100) / 150, 9)
  })
  it('aSparseTickSeesTheWholeStoryBetween', () => {
    // Speech 0..200, silence to 1000, then up over 600 ms: 300 ms into the way up at 1300.
    ducker.remoteLevel(0.5, 0)
    expect(gainAt(1_300)).toBeCloseTo(DUCKED + 0.749 * 0.5, 9)
    expect(gainAt(1_600)).toBeCloseTo(FULL, 9)
  })
  it('speechThatReturnsDuringTheReleaseDucksFromWhereTheGainIs', () => {
    ducker.remoteLevel(0.5, 0)
    expect(gainAt(1_300)).toBeCloseTo(0.6255, 9)
    ducker.remoteLevel(0.5, 1_300)
    // 40 ms of the 150 ms swing, then the 0.3745 left takes 75 ms in all.
    expect(gainAt(1_340)).toBeCloseTo(0.6255 - (0.749 * 40) / 150, 9)
    expect(gainAt(1_375)).toBeCloseTo(DUCKED, 9)
  })
  it('ownVoiceHalvesTheFilm', () => {
    ducker.selfLevel(0.2, 0)
    expect(Math.abs(gainAt(100) - 0.5)).toBeLessThan(1e-3)
    expect(gainAt(150)).toBeCloseTo(0.5, 9)
    expect(gainAt(199)).toBeCloseTo(0.5, 9)
  })
  it('ownVoiceComesBackLikeTheOthers', () => {
    ducker.selfLevel(0.2, 0)
    expect(gainAt(1_000)).toBeCloseTo(0.5, 9)
    expect(gainAt(1_600)).toBeCloseTo(1.0, 9)
  })
  it('whenBothSpeakTheLowerGainWins', () => {
    ducker.selfLevel(0.2, 0)
    ducker.remoteLevel(0.2, 0)
    expect(gainAt(150)).toBeCloseTo(DUCKED, 9)
  })
  it('whenOthersStopWhileOwnVoiceGoesOnTheGainRisesToOwnLevel', () => {
    ducker.remoteLevel(0.5, 0)
    speak(0.2, 0, 2_000, 'self')
    expect(gainAt(2_000)).toBeCloseTo(0.5, 9)
  })
  it('aReadingFromThePastIsReadAsNow', () => {
    ducker.tick(1_000)
    ducker.remoteLevel(0.5, 500)
    expect(gainAt(1_150)).toBeCloseTo(DUCKED, 9)
  })
  it('applyIsCalledOnlyWhenTheGainChanged', () => {
    ducker.remoteLevel(0.5, 0)
    ducker.tick(150)
    const count = applied.length
    ducker.tick(150)
    ducker.tick(160)
    expect(applied).toHaveLength(count)
  })
  it('theThresholdsAreThePlansNumbers', () => {
    expect(DUCK_LEVEL_THRESHOLD).toBe(0.04)
    expect(DUCK_HOLD_MS).toBe(200)
    expect(DUCK_GAIN).toBe(0.251)
    expect(DUCK_SELF_GAIN).toBe(0.5)
    expect(DUCK_ATTACK_MS).toBe(150)
    expect(DUCK_SILENCE_MS).toBe(800)
    expect(DUCK_RELEASE_MS).toBe(600)
  })
})
