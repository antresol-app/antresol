// The rules every client follows to keep one title in step: where the shared position is now, and how a client that
// is off it catches up. The numbers are the same on the web, on iPhone and on Android.
import type { TogetherState } from '../api/types'

/** Drift under this (seconds) is left alone. */
export const SYNC_IGNORE_DRIFT_SEC = 0.15
/** Drift over this (seconds) is a seek; from SYNC_IGNORE_DRIFT_SEC up to it the speed is nudged. */
export const SYNC_SEEK_DRIFT_SEC = 2.0
/** A speed nudge ends when the drift is under this (seconds). */
export const SYNC_RELEASE_DRIFT_SEC = 0.05
/** The speed of a client that is ahead of the shared position. */
export const SYNC_RATE_SLOW = 0.95
/** The speed of a client that is behind it. */
export const SYNC_RATE_FAST = 1.05
/** Somebody buffering for longer than this (seconds) pauses everyone, with «Ожидаем: <имя>» (a name is never declined). */
export const SYNC_BUFFER_WAIT_SEC = 1.0
/** «Начать без него» shows after this (milliseconds) of waiting. */
export const SYNC_START_WITHOUT_MS = 20_000

/** What a client does to follow the shared position. */
export type Correction = { kind: 'none' } | { kind: 'rate'; rate: 0.95 | 1.05 } | { kind: 'seek'; to: number }

/**
 * Where the title should be now, in seconds: the state's position, moved on by the time since `atMs` at the state's
 * rate when it plays. `nowServerMs` is the server's clock (this device's plus the offset of estimateOffset); a clock
 * that is a little behind the state's moment adds nothing, and a title never starts before its start.
 */
export function expectedPosition(s: TogetherState, nowServerMs: number): number {
  if (!s.playing) return Math.max(0, s.position)
  const elapsedSec = Math.max(0, nowServerMs - s.atMs) / 1000
  return Math.max(0, s.position + elapsedSec * s.rate)
}

/**
 * What to do when this client is at `local` seconds and should be at `expected`: nothing when the drift is under
 * 150 ms; a speed of 0.95 (ahead) or 1.05 (behind) from 150 ms to 2 s (both ends included); a seek to `expected`
 * over 2 s.
 *
 * Stateless, so a nudge that was begun ends only when the caller says it is in force with `rateActive`: it then
 * goes on while the drift is 50 ms or more (not only 150 ms) and `none` means the speed goes back to 1.0.
 */
export function correction(local: number, expected: number, rateActive = false): Correction {
  const drift = local - expected
  const size = Math.abs(drift)
  if (size > SYNC_SEEK_DRIFT_SEC) return { kind: 'seek', to: expected }
  const floor = rateActive ? SYNC_RELEASE_DRIFT_SEC : SYNC_IGNORE_DRIFT_SEC
  if (size < floor) return { kind: 'none' }
  return { kind: 'rate', rate: drift > 0 ? SYNC_RATE_SLOW : SYNC_RATE_FAST }
}
