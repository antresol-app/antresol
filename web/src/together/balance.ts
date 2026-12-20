// The film/voices balance of a session: one slider, b in [0, 1], 0.5 by default, kept on this device only (not sent
// to the server or the other members). It sets how loud the others' voices are and how far the film goes down while
// somebody speaks. The same numbers, point for point, as the Android and iPhone ports.
//
// - voice gain, dB: −2 + 12·b            (b = 0: −2 dB, 0.5: +4 dB = ×1.585, 1: +10 dB)
// - film while another member speaks, dB: −6 − 28·b         (0: −6 dB = ×0.5, 0.5: −20 dB = ×0.1, 1: −34 dB)
// - film while only this device speaks: half of that in dB  (0.5: −10 dB = ×0.316)
//
// The web plays a voice through its media element, never above full volume: Chrome cancels the echo only of a remote
// voice an element plays (one played through the page's audio graph comes back from the speakers into the
// microphone, and the others hear themselves as a reverb). What the voice cannot gain there the film loses while
// another member speaks, so the voice stands as far above the film as on the phones (0.5: voice 0 dB, film −24 dB).

export const BALANCE_KEY = 'together.balance'
export const BALANCE_DEFAULT = 0.5

const linear = (db: number) => 10 ** (db / 20)
const clamp = (b: number) => (Number.isFinite(b) ? Math.min(1, Math.max(0, b)) : BALANCE_DEFAULT)

/** The others' voices' gain (linear) at balance `b`; above 1 it must pass a limiter. */
export const voiceGain = (b: number): number => linear(-2 + 12 * clamp(b))

/** The film's gain while another member speaks. */
export const duckGain = (b: number): number => linear(-6 - 28 * clamp(b))

/** The web's voice volume (its media element's, 0..1) at balance `b`. */
export const elementVoiceVolume = (b: number): number => Math.min(1, voiceGain(b))

/** The web's film gain while another member speaks: duckGain, lower by what the voice could not gain. */
export const elementDuckGain = (b: number): number => duckGain(b) / Math.max(1, voiceGain(b))

/** The film's gain while only this device's own voice speaks. */
export const selfDuckGain = (b: number): number => linear((-6 - 28 * clamp(b)) / 2)

/** The stored balance; the default when there is none (or it is not a number in 0..1). */
export function loadBalance(): number {
  try {
    const raw = localStorage.getItem(BALANCE_KEY)
    if (raw === null || raw.trim() === '') return BALANCE_DEFAULT
    const v = Number(raw)
    return Number.isFinite(v) && v >= 0 && v <= 1 ? v : BALANCE_DEFAULT
  } catch {
    return BALANCE_DEFAULT
  }
}

export function saveBalance(b: number): void {
  try {
    localStorage.setItem(BALANCE_KEY, String(clamp(b)))
  } catch {
    // a private window without storage: the balance holds until the page closes
  }
}
