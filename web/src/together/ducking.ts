// Turns the film down while somebody speaks. Feed it the level of the incoming voice (remoteLevel: one reading per
// track or the loudest of them) and of this device's microphone (selfLevel) with the time of the reading, and call
// tick now and then (a frame, a timer) so a ramp runs on while nobody speaks; `apply` gets the new gain (1.0 = the
// film as the viewer set it, so multiply it into the player's own volume) whenever it changes.
//
// - A reading at DUCK_LEVEL_THRESHOLD or more is speech, kept for DUCK_HOLD_MS after it (the hold counts as speech,
//   and the silence below starts after it). With a remoteSustainMs above 0 another member's voice starts to count
//   only after it has been at the threshold, without a gap, for that long (a voice that is already counted goes on
//   with every reading at the threshold); this device's own voice never waits.
// - Another member's speech: gain goes to elementDuckGain(balance) (the web's: the voice stops at full volume) in DUCK_ATTACK_MS; this device's own: to
//   selfDuckGain(balance); both: the lower one. The balance (balance.ts) is the viewer's film/voices slider, and may
//   change at any time (setBalance): the gain then heads for the new level.
// - After DUCK_SILENCE_MS without speech (counted from the end of the hold) the gain goes back to 1.0 in
//   DUCK_RELEASE_MS; before that it stays where it is.
// - A ramp is as steep as the full one, so a short step takes proportionally less; time is in milliseconds on any
//   monotonic clock, and a reading or tick from the past is read as now.
// The same rules, number for number, as the Android and iPhone ports.

import { BALANCE_DEFAULT, elementDuckGain as duckGain, selfDuckGain } from './balance'

/** The incoming voice's level (RMS, 0..1) from which somebody counts as speaking. */
export const DUCK_LEVEL_THRESHOLD = 0.04
/** Speech is kept for this long (ms) after the last loud reading, so the gaps between words do not end it. */
export const DUCK_HOLD_MS = 200
/**
 * How long another member's voice has to stay at DUCK_LEVEL_THRESHOLD or more, without a gap, before it ducks the
 * film (ms): a short leak of the film through somebody's microphone is not speech. The session gives it to the Ducker.
 */
export const DUCK_REMOTE_SUSTAIN_MS = 200
/** The film goes from full to the ducked gain in this time (ms). */
export const DUCK_ATTACK_MS = 150
/** The film comes back this long (ms) after speech ended… */
export const DUCK_SILENCE_MS = 800
/** …and goes from the ducked gain to full in this time (ms). */
export const DUCK_RELEASE_MS = 600

export class Ducker {
  /** The gain now, as of the last call. */
  gain = 1.0

  private applied = 1.0
  private cursor: number | null = null
  private remoteLoudAt: number | null = null
  /** Since when the incoming voice has been at the threshold without a gap; null while it is under it. */
  private remoteAboveSince: number | null = null
  private selfLoudAt: number | null = null
  private balance = BALANCE_DEFAULT

  constructor(
    private readonly apply: (gain: number) => void,
    private readonly remoteSustainMs = 0,
  ) {}

  /** The viewer moved the balance slider: the ducked levels follow, from the next reading or tick. */
  setBalance(b: number, nowMs?: number): void {
    if (nowMs !== undefined) this.advance(nowMs)
    this.balance = b
    if (nowMs !== undefined) this.publish()
  }

  remoteLevel(level: number, nowMs: number): void {
    const now = this.advance(nowMs)
    if (level >= DUCK_LEVEL_THRESHOLD) {
      const since = this.remoteAboveSince ?? now
      this.remoteAboveSince = since
      // a voice that counts goes on with every loud reading; a new one has to last
      if (speaking(this.remoteLoudAt, now) || now - since >= this.remoteSustainMs) this.remoteLoudAt = now
    } else {
      this.remoteAboveSince = null
    }
    this.publish()
  }

  selfLevel(level: number, nowMs: number): void {
    const now = this.advance(nowMs)
    if (level >= DUCK_LEVEL_THRESHOLD) this.selfLoudAt = now
    this.publish()
  }

  tick(nowMs: number): void {
    this.advance(nowMs)
    this.publish()
  }

  private publish() {
    if (this.gain !== this.applied) {
      this.applied = this.gain
      this.apply(this.gain)
    }
  }

  /** Runs the gain on to `nowMs` (the state is the same between two calls, so it runs by pieces); returns the time it reached. */
  private advance(nowMs: number): number {
    const from = this.cursor
    if (from === null) {
      this.cursor = nowMs
      return nowMs
    }
    if (nowMs <= from) return from
    let t = from
    while (t < nowMs) {
      const next = Math.min(nowMs, this.nextChangeAfter(t))
      this.gain = approach(this.gain, this.targetAt(t), next - t, this.balance)
      t = next
    }
    this.cursor = nowMs
    return nowMs
  }

  /** When nobody has spoken any more: the end of the later hold. Null when nobody ever spoke. */
  private silentSince(): number | null {
    const heard = [this.remoteLoudAt, this.selfLoudAt].filter((x): x is number => x !== null)
    return heard.length === 0 ? null : Math.max(...heard) + DUCK_HOLD_MS
  }

  /** Where the gain heads at `t`; the gain itself while it waits out the silence. */
  private targetAt(t: number): number {
    if (speaking(this.remoteLoudAt, t)) return duckGain(this.balance)
    if (speaking(this.selfLoudAt, t)) return selfDuckGain(this.balance)
    const since = this.silentSince()
    return since === null || t >= since + DUCK_SILENCE_MS ? 1.0 : this.gain
  }

  /** The next moment after `t` at which targetAt may change. */
  private nextChangeAfter(t: number): number {
    const since = this.silentSince()
    const candidates = [
      this.remoteLoudAt === null ? null : this.remoteLoudAt + DUCK_HOLD_MS,
      this.selfLoudAt === null ? null : this.selfLoudAt + DUCK_HOLD_MS,
      since === null ? null : since + DUCK_SILENCE_MS,
    ].filter((x): x is number => x !== null && x > t)
    return candidates.length === 0 ? Infinity : Math.min(...candidates)
  }
}

const speaking = (loudAt: number | null, t: number) => loudAt !== null && t < loudAt + DUCK_HOLD_MS

/** A ramp is as steep as the full one (to the other members' ducked gain). */
function approach(from: number, to: number, dtMs: number, balance: number): number {
  const swing = 1.0 - duckGain(balance)
  return to < from ? Math.max(to, from - (swing / DUCK_ATTACK_MS) * dtMs) : Math.min(to, from + (swing / DUCK_RELEASE_MS) * dtMs)
}
