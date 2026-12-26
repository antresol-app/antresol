// The connection's speed, kept between streams. hls.js knows nothing of it at
// a start: it begins with the lowest quality and, with a long buffer already
// filled, shows it for up to half a minute. With the last stream's speed it
// begins with the quality the connection carries.
import type Hls from 'hls.js'

const KEY = 'antresol.stream.speed'
const KEEP_MS = 24 * 3600_000
/** hls.js's own guess, in bit/s: a slower connection needs no memory. */
const DEFAULT_BPS = 500_000
/** More than any quality asks for; a home server's own speed says little about the source's. */
const MAX_BPS = 40_000_000
/** The connection may have become slower since. */
const CAUTION = 0.7

/** The speed to begin with (undefined: not known). */
export function startSpeed(now = Date.now()): number | undefined {
  try {
    const { bps, at } = JSON.parse(localStorage.getItem(KEY) ?? '') as { bps?: unknown; at?: unknown }
    if (typeof bps !== 'number' || typeof at !== 'number' || !(now - at >= 0 && now - at < KEEP_MS)) return undefined
    const v = Math.min(bps * CAUTION, MAX_BPS)
    return v > DEFAULT_BPS ? v : undefined
  } catch {
    return undefined
  }
}

function keepSpeed(bps: number) {
  if (!Number.isFinite(bps) || bps <= 0) return
  try {
    localStorage.setItem(KEY, JSON.stringify({ bps: Math.round(bps), at: Date.now() }))
  } catch {
    /* private mode */
  }
}

/** hls.js options for a start at speed. */
export const speedConfig = (speed: number | undefined) =>
  speed ? { abrEwmaDefaultEstimate: speed, abrEwmaDefaultEstimateMax: speed } : {}

/**
 * Keeps the speed measured as hls plays. held: it began with a kept speed. A
 * first fragment is short and its measure low, which would drop the quality
 * for the next one: the quality is held for that one, unless the measure says
 * the connection is really slower than it.
 */
export function followSpeed(hls: Hls, Events: typeof import('hls.js').default.Events, held: boolean) {
  let n = 0
  hls.on(Events.FRAG_LOADED, (_e, { frag }) => {
    if (frag.type !== 'main') return
    n++
    if (n > 1) keepSpeed(hls.bandwidthEstimate)
    if (!held || n > 2) return
    const bitrate = hls.levels[frag.level]?.bitrate ?? 0
    hls.loadLevel = n === 1 && hls.bandwidthEstimate * 1.5 > bitrate ? frag.level : -1
  })
}
