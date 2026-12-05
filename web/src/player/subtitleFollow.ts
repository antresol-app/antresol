import { isPartialSub, parseVtt, SUB_MAX_FAILURES, subBackoffMs, subRetryable, subRetryMs, type Cue } from './timeline'

/** Tells the server this client asks again for a partial answer: it may then answer with the cues so far without holding the request. */
export const CAPS_HEADER = 'X-Vault-Caps'

/** What the follow loop needs from outside (the tests give their own). */
export interface FollowDeps {
  fetch?: typeof fetch
  wait?: (ms: number, signal: AbortSignal) => Promise<void>
}

/** Resolves after ms, or when the signal aborts. */
function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const done = () => {
      window.clearTimeout(timer)
      signal.removeEventListener('abort', done)
      resolve()
    }
    const timer = window.setTimeout(done, ms)
    signal.addEventListener('abort', done)
  })
}

/**
 * Asks the server for a subtitle track until it is whole. An embedded track
 * takes the server minutes to extract: 503 = ask again; an answer marked
 * partial holds the cues extracted so far (shown at once), and it is asked
 * again until it is whole. A failed ask keeps what was shown and is asked
 * again after a growing pause, up to SUB_MAX_FAILURES in a row; a missing or
 * forbidden track is not asked for again. Resolves when it is whole, given
 * up, or aborted.
 */
export async function followSubtitles(url: string, signal: AbortSignal, onCues: (cues: Cue[]) => void, deps: FollowDeps = {}): Promise<void> {
  const ask = deps.fetch ?? fetch
  const wait = deps.wait ?? sleep
  let shown = false
  let failures = 0
  // the pause before the next ask after a failed one; null: no more asking
  const failed = (retry: boolean): number | null => {
    if (signal.aborted) return null
    if (!shown) onCues([])
    return retry && ++failures < SUB_MAX_FAILURES ? subBackoffMs(failures) : null
  }
  for (;;) {
    let pause: number | null
    try {
      const r = await ask(url, { credentials: 'same-origin', signal, headers: { [CAPS_HEADER]: 'subs-partial' } })
      if (r.status === 503) {
        failures = 0
        pause = subRetryMs(r)
      } else if (!r.ok) {
        pause = failed(subRetryable(r.status))
      } else {
        const vtt = await r.text()
        if (signal.aborted) return
        failures = 0
        shown = true
        onCues(parseVtt(vtt))
        if (!isPartialSub(r)) return
        pause = subRetryMs(r)
      }
    } catch {
      pause = failed(true)
    }
    if (pause === null || signal.aborted) return
    await wait(pause, signal)
    if (signal.aborted) return
  }
}
