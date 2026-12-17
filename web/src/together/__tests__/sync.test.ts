// Where the shared position is, how a client follows it, and the server's clock: the numbers every platform
// shares (the Android and iPhone ports run the same cases under the same names).
import { describe, expect, it } from 'vitest'
import type { TogetherState } from '../../api/types'
import { estimateOffset } from '../clock'
import {
  SYNC_BUFFER_WAIT_SEC,
  SYNC_IGNORE_DRIFT_SEC,
  SYNC_RATE_FAST,
  SYNC_RATE_SLOW,
  SYNC_RELEASE_DRIFT_SEC,
  SYNC_SEEK_DRIFT_SEC,
  SYNC_START_WITHOUT_MS,
  correction,
  expectedPosition,
} from '../sync'

const state = (over: Partial<TogetherState> = {}): TogetherState => ({ itemId: 7, position: 100, rate: 1, playing: true, atMs: 50_000, by: 2, seq: 3, ...over })

describe('expectedPosition', () => {
  it('expectedPositionOfAPausedStateDoesNotMove', () => {
    expect(expectedPosition(state({ playing: false }), 80_000)).toBeCloseTo(100, 9)
  })
  it('expectedPositionOfAPlayingStateAdvancesWithTheServersClock', () => {
    expect(expectedPosition(state(), 50_000)).toBeCloseTo(100, 9)
    expect(expectedPosition(state(), 52_500)).toBeCloseTo(102.5, 9)
  })
  it('expectedPositionAdvancesAtTheStatesRate', () => {
    expect(expectedPosition(state({ rate: 1.5 }), 53_333 + 1)).toBeCloseTo(105, 2)
    expect(expectedPosition(state({ rate: 2 }), 55_000)).toBeCloseTo(110, 9)
  })
  it('aClockBehindTheStatesMomentAddsNothing', () => {
    expect(expectedPosition(state(), 49_000)).toBeCloseTo(100, 9)
  })
  it('theTitleNeverStartsBeforeItsStart', () => {
    expect(expectedPosition(state({ position: -3, playing: false }), 0)).toBeCloseTo(0, 9)
  })
})

describe('correction', () => {
  it('correctionAtOneHundredMsDoesNothing', () => {
    expect(correction(10.1, 10.0)).toEqual({ kind: 'none' })
    expect(correction(10.0, 10.1)).toEqual({ kind: 'none' })
  })
  it('correctionAtHalfASecondNudgesTheSpeed', () => {
    expect(correction(10.0, 10.5)).toEqual({ kind: 'rate', rate: 1.05 })
    expect(correction(10.5, 10.0)).toEqual({ kind: 'rate', rate: 0.95 })
  })
  it('correctionJustUnderTwoSecondsStillNudgesTheSpeed', () => {
    expect(correction(10.0, 11.9)).toEqual({ kind: 'rate', rate: 1.05 })
    expect(correction(11.9, 10.0)).toEqual({ kind: 'rate', rate: 0.95 })
  })
  it('correctionOverTwoSecondsSeeksToTheExpectedPosition', () => {
    expect(correction(10.0, 12.5)).toEqual({ kind: 'seek', to: 12.5 })
    expect(correction(12.5, 10.0)).toEqual({ kind: 'seek', to: 10.0 })
  })
  it('theThresholdsThemselvesBelongToTheNudge', () => {
    expect(correction(10.0, 10.15)).toEqual({ kind: 'rate', rate: 1.05 })
    expect(correction(10.0, 12.0)).toEqual({ kind: 'rate', rate: 1.05 })
    expect(correction(10.0, 12.0001)).toEqual({ kind: 'seek', to: 12.0001 })
  })
  it('aNudgeInForceGoesOnUntilTheDriftIsUnderFiftyMs', () => {
    expect(correction(10.1, 10.0)).toEqual({ kind: 'none' })
    expect(correction(10.1, 10.0, true)).toEqual({ kind: 'rate', rate: 0.95 })
    expect(correction(10.0, 10.06, true)).toEqual({ kind: 'rate', rate: 1.05 })
    expect(correction(10.0, 10.04, true)).toEqual({ kind: 'none' })
    expect(correction(10.0, 13.0, true)).toEqual({ kind: 'seek', to: 13.0 })
  })
  it('theRatesAndLimitsAreThePlansNumbers', () => {
    expect(SYNC_RATE_SLOW).toBe(0.95)
    expect(SYNC_RATE_FAST).toBe(1.05)
    expect(SYNC_IGNORE_DRIFT_SEC).toBe(0.15)
    expect(SYNC_SEEK_DRIFT_SEC).toBe(2.0)
    expect(SYNC_RELEASE_DRIFT_SEC).toBe(0.05)
    expect(SYNC_BUFFER_WAIT_SEC).toBe(1.0)
    expect(SYNC_START_WITHOUT_MS).toBe(20_000)
  })
})

describe('estimateOffset', () => {
  /** A round trip of `rtt` ms that left at `sent` and was answered at the server time that makes the offset `offset`. */
  const sample = (sent: number, rtt: number, offset: number) => ({ sentMs: sent, serverMs: sent + rtt / 2 + offset, recvMs: sent + rtt })

  it('estimateOffsetOfOneSampleIsItsOffset', () => {
    expect(estimateOffset([sample(10_000, 40, 1_500)])).toBeCloseTo(1_500, 9)
  })
  it('estimateOffsetIgnoresAnOutlier', () => {
    const samples = [
      sample(1_000, 40, 1_500),
      sample(2_000, 44, 1_502),
      sample(3_000, 900, 1_900), // a slow answer that landed asymmetric
      sample(4_000, 38, 1_498),
      sample(5_000, 42, 1_501),
    ]
    expect(estimateOffset(samples)).toBeCloseTo(1_501, 9)
  })
  it('estimateOffsetOfAnEvenCountIsTheMeanOfTheMiddleTwo', () => {
    const samples = [sample(1_000, 40, 100), sample(2_000, 40, 110), sample(3_000, 40, 500), sample(4_000, 40, 90)]
    expect(estimateOffset(samples)).toBeCloseTo(105, 9)
  })
  it('estimateOffsetWithoutSamplesIsZero', () => {
    expect(estimateOffset([])).toBe(0)
  })
  it('theOffsetIsServerMinusTheMidpointOfTheRoundTrip', () => {
    // Sent at 1000, answered at 1100 by a server clock reading 5090: the midpoint 1050 is 4040 behind it.
    expect(estimateOffset([{ sentMs: 1_000, serverMs: 5_090, recvMs: 1_100 }])).toBeCloseTo(4_040, 9)
  })
})
