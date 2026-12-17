// The server's clock as seen from this device: a few round trips to GET /api/me/together/clock, and the offset is
// the median of what each says, so a slow answer or two do not move it.
import type { ClockSample } from '../api/types'

/**
 * The offset of the server's clock from this device's, in milliseconds (add it to this device's time to get the
 * server's): the median over `samples` of `serverMs - (sentMs + recvMs) / 2`; the mean of the middle two for an even
 * count. 0 without samples.
 */
export function estimateOffset(samples: readonly ClockSample[]): number {
  if (samples.length === 0) return 0
  const offsets = samples.map((s) => s.serverMs - (s.sentMs + s.recvMs) / 2).sort((a, b) => a - b)
  const mid = Math.floor(offsets.length / 2)
  return offsets.length % 2 === 1 ? offsets[mid]! : (offsets[mid - 1]! + offsets[mid]!) / 2
}
