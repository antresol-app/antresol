// The room's data channel: one JSON object per message, its kind in `t`. The same format on the web, on iPhone and
// on Android (docs/together.md lists it, with the rules of seq, ready and ordering, for the other clients):
//
//   t        fields                     meaning
//   state    s: TogetherState,          the position changed (play, pause, seek, speed, another title); `server` marks
//            server?: true              the server's own state, passed on by a client whose put it turned down
//   react    e (one of REACTIONS), by   a reaction; it floats up at the left edge for 2 s on every screen
//   wait     by, waiting                `by` cannot show a picture (buffering, or loading before a film starts):
//                                       everyone pauses, «Ожидаем: <имя>»; waiting false: it is ready
//   hello                               a newcomer asks for the state; the answer is a `state`
import type { TogetherState } from '../api/types'

/** The five reactions, in the order the apps offer them. */
export const REACTIONS = ['❤️', '😂', '😮', '😢', '👏'] as const
export type Reaction = (typeof REACTIONS)[number]

/** How long a reaction floats on every screen (ms). */
export const REACTION_MS = 2_000

export type TogetherMessage =
  | { t: 'state'; s: TogetherState; server?: true }
  | { t: 'react'; e: Reaction; by: number }
  | { t: 'wait'; by: number; waiting: boolean }
  | { t: 'hello' }

export function encodeMessage(m: TogetherMessage): string {
  return JSON.stringify(m)
}

const isObject = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)
const isNumber = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v)

/** A state field: the number, or the default when the sender left it out; null for a field of another type. */
function num(o: Record<string, unknown>, key: string, fallback: number): number | null {
  const v = o[key]
  if (v === undefined || v === null) return fallback
  return isNumber(v) ? v : null
}

function readState(v: unknown): TogetherState | null {
  if (!isObject(v)) return null
  const playing = v.playing === undefined || v.playing === null ? false : v.playing
  if (typeof playing !== 'boolean') return null
  const itemId = num(v, 'itemId', 0)
  const position = num(v, 'position', 0)
  const rate = num(v, 'rate', 1)
  const atMs = num(v, 'atMs', 0)
  const by = num(v, 'by', 0)
  const seq = num(v, 'seq', 0)
  if (itemId === null || position === null || rate === null || atMs === null || by === null || seq === null) return null
  return { itemId, position, rate, playing, atMs, by, seq }
}

/**
 * A message the channel carried, or null for what is not one of ours: not JSON, an unknown `t`, a field missing or
 * of another type, or a reaction that is not one of REACTIONS (a newer client's). Never throws. A state's fields the
 * sender left out read as their defaults.
 */
export function decodeMessage(data: string | Uint8Array): TogetherMessage | null {
  let o: unknown
  try {
    o = JSON.parse(typeof data === 'string' ? data : new TextDecoder('utf-8', { fatal: true }).decode(data))
  } catch {
    return null
  }
  if (!isObject(o)) return null
  switch (o.t) {
    case 'state': {
      const s = readState(o.s)
      // `server` is only ever the literal true; anything else reads as a state of the sender's own
      return s ? (o.server === true ? { t: 'state', s, server: true } : { t: 'state', s }) : null
    }
    case 'react':
      return (REACTIONS as readonly unknown[]).includes(o.e) && isNumber(o.by) ? { t: 'react', e: o.e as Reaction, by: o.by } : null
    case 'wait':
      return isNumber(o.by) && typeof o.waiting === 'boolean' ? { t: 'wait', by: o.by, waiting: o.waiting } : null
    case 'hello':
      return { t: 'hello' }
    default:
      return null
  }
}
