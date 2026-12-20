// The film's volume while somebody speaks: at the default balance −24 dB for another member (−20 dB, and the 4 dB the web's voice cannot gain), −10 dB for this device's own voice; the balance moves both.
import { beforeEach, describe, expect, it } from 'vitest'
import {
  DUCK_ATTACK_MS,
  DUCK_HOLD_MS,
  DUCK_LEVEL_THRESHOLD,
  DUCK_RELEASE_MS,
  DUCK_REMOTE_SUSTAIN_MS,
  DUCK_SILENCE_MS,
  Ducker,
} from '../ducking'
import { elementDuckGain as duckGain, selfDuckGain } from '../balance'

const FULL = 1.0
/** At the default balance (0.5): −24 dB and −10 dB. */
const DUCKED = duckGain(0.5)
const SELF = selfDuckGain(0.5)
/** How far the full ramp falls. */
const SWING = 1 - DUCKED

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
  it('anotherMembersSpeechDucksTheFilmTo24DbInOneHundredFiftyMs', () => {
    ducker.remoteLevel(0.5, 0)
    expect(gainAt(75)).toBeCloseTo(1 - SWING / 2, 9)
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
    expect(gainAt(100)).toBeCloseTo(1 - (SWING * 100) / 150, 9)
  })
  it('aSparseTickSeesTheWholeStoryBetween', () => {
    // Speech 0..200, silence to 1000, then up over 600 ms: 300 ms into the way up at 1300.
    ducker.remoteLevel(0.5, 0)
    expect(gainAt(1_300)).toBeCloseTo(DUCKED + SWING * 0.5, 9)
    expect(gainAt(1_600)).toBeCloseTo(FULL, 9)
  })
  it('speechThatReturnsDuringTheReleaseDucksFromWhereTheGainIs', () => {
    ducker.remoteLevel(0.5, 0)
    expect(gainAt(1_300)).toBeCloseTo(1 - SWING / 2, 9)
    ducker.remoteLevel(0.5, 1_300)
    // 40 ms of the 150 ms swing, then the half swing left takes 75 ms in all.
    expect(gainAt(1_340)).toBeCloseTo(1 - SWING / 2 - (SWING * 40) / 150, 9)
    expect(gainAt(1_375)).toBeCloseTo(DUCKED, 9)
  })
  it('ownVoiceTurnsTheFilmDownByHalfTheDecibels', () => {
    ducker.selfLevel(0.2, 0)
    expect(gainAt(100)).toBeCloseTo(1 - (SWING * 100) / 150, 9)
    expect(gainAt(150)).toBeCloseTo(SELF, 9)
    expect(gainAt(199)).toBeCloseTo(SELF, 9)
  })
  it('ownVoiceComesBackLikeTheOthers', () => {
    ducker.selfLevel(0.2, 0)
    expect(gainAt(1_000)).toBeCloseTo(SELF, 9)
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
    expect(gainAt(2_000)).toBeCloseTo(SELF, 9)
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
    expect(DUCK_ATTACK_MS).toBe(150)
    expect(DUCK_SILENCE_MS).toBe(800)
    expect(DUCK_RELEASE_MS).toBe(600)
    expect(DUCK_REMOTE_SUSTAIN_MS).toBe(200)
  })

  // A voice has to last 200 ms at the threshold before it ducks: a short leak of the film through a microphone is
  // not speech. The same cases, number for number, as the iPhone port's.
  describe('with the remote sustain', () => {
    let sustained: Ducker
    beforeEach(() => {
      sustained = new Ducker((g) => applied.push(g), DUCK_REMOTE_SUSTAIN_MS)
    })

    it('aShortLeakDoesNotDuckButASustainedVoiceDoes', () => {
      // 150 ms loud (readings every 50 ms), then quiet: nothing was ever applied
      for (let t = 0; t <= 150; t += 50) sustained.remoteLevel(0.2, t)
      sustained.remoteLevel(0.0, 200)
      sustained.tick(2_000)
      expect(sustained.gain).toBe(FULL)
      expect(applied).toEqual([])

      // loud for 200 ms without a gap: it counts from the reading that completes the 200 ms, and the ramp starts there
      for (let t = 3_000; t <= 3_200; t += 50) sustained.remoteLevel(0.2, t)
      sustained.tick(3_350)
      expect(sustained.gain).toBeCloseTo(DUCKED, 9)
    })
    it('theRampStartsAtTheReadingThatCompletesTheSustain', () => {
      for (let t = 0; t <= 200; t += 50) sustained.remoteLevel(0.2, t)
      expect(sustained.gain).toBe(FULL)
      sustained.tick(275)
      expect(sustained.gain).toBeCloseTo(1 - (SWING * 75) / 150, 9)
    })
    it('aGapRestartsTheSustainOfAVoiceThatDidNotCountYet', () => {
      sustained.remoteLevel(0.2, 0)
      sustained.remoteLevel(0.2, 100)
      sustained.remoteLevel(0.0, 150)
      sustained.remoteLevel(0.2, 200)
      sustained.remoteLevel(0.2, 300)
      sustained.tick(1_000)
      expect(sustained.gain).toBe(FULL)
    })
    it('aVoiceThatCountsIsHeldThroughAShortGap', () => {
      for (let t = 0; t <= 200; t += 50) sustained.remoteLevel(0.2, t)
      // a breath between words, shorter than the hold: the next loud reading goes on at once
      sustained.remoteLevel(0.0, 250)
      sustained.remoteLevel(0.2, 300)
      sustained.remoteLevel(0.0, 350)
      sustained.tick(1_000)
      expect(sustained.gain).toBeCloseTo(DUCKED, 9)
    })
    it('aVoiceThatCountedHasToLastAgainOnceItsHoldRanOut', () => {
      for (let t = 0; t <= 200; t += 50) sustained.remoteLevel(0.2, t)
      // quiet past the hold and the silence, the film is back; a new short burst does not duck it
      sustained.remoteLevel(0.0, 250)
      sustained.tick(2_000)
      expect(sustained.gain).toBe(FULL)
      sustained.remoteLevel(0.2, 2_000)
      sustained.remoteLevel(0.2, 2_050)
      sustained.tick(2_500)
      expect(sustained.gain).toBe(FULL)
    })
    it('ownVoiceNeverWaitsForTheSustain', () => {
      sustained.selfLevel(0.2, 0)
      sustained.tick(150)
      expect(sustained.gain).toBeCloseTo(SELF, 9)
    })
    it('withoutASustainASingleLoudReadingDucks', () => {
      // the default, as in every case above this block
      ducker.remoteLevel(0.2, 0)
      expect(gainAt(150)).toBeCloseTo(DUCKED, 9)
    })
    it('theHoldCountsAsSpeechAndTheSilenceStartsAfterIt', () => {
      // the last loud reading at 200 keeps the film down to 200 + 200 + 800 = 1200 ms and no rise has begun at 1199
      for (let t = 0; t <= 200; t += 50) sustained.remoteLevel(0.5, t)
      sustained.tick(1_199)
      expect(sustained.gain).toBeCloseTo(DUCKED, 9)
      sustained.tick(1_201)
      expect(sustained.gain).toBeGreaterThan(DUCKED)
    })
  })

  // The viewer's balance moves where the film goes while somebody speaks (balance.ts); timings stay as they are.
  describe('with a balance', () => {
    const at = (b: number) => {
      const d = new Ducker((g) => applied.push(g))
      d.setBalance(b)
      return d
    }
    it('theBalanceSetsHowFarAnotherMembersSpeechDucksTheFilm', () => {
      for (const [b, db] of [
        [0, -6],
        [0.5, -24],
        [1, -44],
      ] as const) {
        const d = at(b)
        d.remoteLevel(0.5, 0)
        d.tick(150)
        expect(d.gain).toBeCloseTo(10 ** (db / 20), 9)
      }
    })
    it('theBalanceSetsHowFarOwnVoiceDucksTheFilmHalfTheDecibels', () => {
      for (const [b, db] of [
        [0, -3],
        [0.5, -10],
        [1, -17],
      ] as const) {
        const d = at(b)
        d.selfLevel(0.5, 0)
        d.tick(150)
        expect(d.gain).toBeCloseTo(10 ** (db / 20), 9)
      }
    })
    it('theAttackAndReleaseTimesDoNotMoveWithTheBalance', () => {
      const d = at(1)
      d.remoteLevel(0.5, 0)
      d.tick(75)
      expect(d.gain).toBeCloseTo(1 - (1 - duckGain(1)) / 2, 9)
      d.tick(150)
      expect(d.gain).toBeCloseTo(duckGain(1), 9)
      // the one reading at 0: held to 200, 800 ms of silence, back to full 600 ms after (1600)
      d.tick(1_000 + 600)
      expect(d.gain).toBeCloseTo(1, 9)
    })
    it('movingTheSliderWhileTheFilmIsDuckedMakesItHeadForTheNewLevel', () => {
      const d = at(0.5)
      for (let t = 0; t <= 1_000; t += 50) d.remoteLevel(0.5, t)
      expect(d.gain).toBeCloseTo(duckGain(0.5), 9)
      d.setBalance(1, 1_000)
      for (let t = 1_050; t <= 1_400; t += 50) d.remoteLevel(0.5, t)
      expect(d.gain).toBeCloseTo(duckGain(1), 9)
      // a higher level is reached at the release's pace, not with a jump
      d.setBalance(0, 1_400)
      d.remoteLevel(0.5, 1_450)
      expect(d.gain).toBeGreaterThan(duckGain(1))
      expect(d.gain).toBeLessThan(duckGain(0))
      for (let t = 1_500; t <= 2_500; t += 50) d.remoteLevel(0.5, t)
      expect(d.gain).toBeCloseTo(duckGain(0), 9)
    })
  })
})
