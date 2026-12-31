// Saves the reading position: 2 s after the reader stops moving, at once
// (keepalive) when the page is hidden or closed, and when the reader closes.
// The position the book was opened at is not saved again (opening a book is
// not reading it). Failed saves are retried with the next move and reported
// after two in a row. Each position is queued (offline/store) until the
// server has it, so one reached without the server goes out when it is back.
// While a jump to another profile's place is held (`hold(true)`, «Семья»),
// nothing is saved: the reader only looks there until it reads on.
// Each save says which stored place the reader saw last (its updatedAt), so
// a reader left open does not write over one saved meanwhile on another
// device: the server refuses (409) and that place stands until the next move
// here. Saves go out one at a time, each under the answer to the one before.
// A reader coming back to the front asks where the book is now and goes
// there (`onRemote`) unless it has moved on since.
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ApiError, getProgress, saveReading } from '../api/client'
import type { ItemProgress } from '../api/types'
import { rememberProgress, settleProgress, settlesProgress, unconditionProgress } from '../offline/store'
import { t } from '../i18n'

export interface ReadingPosition {
  /** EPUB CFI or `page:N`. */
  locator: string
  /** 0..1 */
  fraction: number
}

export const SAVE_DEBOUNCE_MS = 2000
const REPORT_AFTER = 2

/** The stored position a book opened at, with its time (GET /api/books/{id}). */
export type StoredPosition = ReadingPosition & { updatedAt?: string }

/** The stored place as last seen; updatedAt '' and locator '': none. */
interface Seen {
  updatedAt: string
  locator: string
}

/** undefined: not known (a copy saved by an older app), so saves carry no condition. */
function seenOf(initial: StoredPosition | null | undefined): Seen | undefined {
  if (initial === null) return { updatedAt: '', locator: '' }
  if (initial?.updatedAt === undefined) return undefined
  return { updatedAt: initial.updatedAt, locator: initial.locator }
}

const keyOf = (p: ReadingPosition) => `${p.locator}|${p.fraction}`

type Flush = (keepalive?: boolean) => Promise<void>

/** Callable as `flush` itself (the original API), or destructured. */
export type ReadingProgressApi = Flush & {
  /** Saves a pending position now (resolves when sent or failed). */
  flush: Flush
  /** Russian note when saving keeps failing, else null. */
  error: string | null
  /** true: the position is another profile's place, not saved until released (the reader moved on). */
  hold: (on: boolean) => void
}

/**
 * `pos` is the position to save (set it only after the reader moved);
 * `initial` is the stored position the book opened at, null when there was
 * none (left out: not known). `onRemote` goes to a place saved meanwhile
 * elsewhere (false: it cannot now) and sets `pos` back to null: going there
 * is not reading it.
 */
export function useReadingProgress(
  itemId: number,
  pos: ReadingPosition | null,
  initial?: StoredPosition | null,
  onRemote?: (p: ReadingPosition) => boolean,
): ReadingProgressApi {
  const latest = useRef<ReadingPosition | null>(null)
  const saved = useRef<string | null>(initial?.locator ? keyOf(initial) : null)
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const failures = useRef(0)
  const held = useRef(false)
  const seen = useRef(seenOf(initial))
  /** Places sent that had no answer: found stored later, they are this reader's own. */
  const unsure = useRef(new Set<string>())
  const sending = useRef<Promise<void> | null>(null)
  const asking = useRef(false)
  const remote = useRef(onRemote)
  remote.current = onRemote
  const [error, setError] = useState<string | null>(null)
  latest.current = pos

  /** Sends one position, queued at `at`; `before` is what was saved before it. */
  const send = useCallback(
    (p: ReadingPosition, at: number, before: string | null, keepalive: boolean, again = false): Promise<void> => {
      const cond = seen.current
      const f = Math.min(1, Math.max(0, p.fraction || 0))
      const request = cond
        ? saveReading(itemId, p.locator, f, keepalive, undefined, cond.updatedAt)
        : saveReading(itemId, p.locator, f, keepalive)
      const answered = () => {
        settleProgress(itemId, at)
        unsure.current.clear()
        failures.current = 0
        setError(null)
      }
      return request.then(
        (place) => {
          if (cond && place) seen.current = { updatedAt: place.updatedAt ?? '', locator: place.locator }
          answered()
        },
        (e: unknown) => {
          const there = cond && e instanceof ApiError && e.status === 409 ? (e.data as ItemProgress | undefined) : undefined
          if (cond && there) {
            seen.current = { updatedAt: there.updatedAt ?? '', locator: there.locator }
            // the place this reader knew (only its time changed) or one it sent itself: send again
            const ours = there.locator === cond.locator || unsure.current.has(there.locator)
            if (there.locator !== p.locator && ours && !again) return send(p, at, before, keepalive, true)
            // there already, or another device's: that stands, and this one is not sent again
            answered()
            return
          }
          if (settlesProgress(e)) settleProgress(itemId, at) // the book is gone; anything else stays queued
          else {
            unsure.current.add(p.locator)
            unconditionProgress(itemId, at)
          }
          // not sent: try again with the next move
          if (saved.current === keyOf(p)) saved.current = before
          console.warn('reading position not saved', e)
          failures.current++
          if (failures.current >= REPORT_AFTER) {
            setError(e instanceof ApiError && e.status === 0 ? t('reader.positionNotSavedOffline') : t('reader.positionNotSaved'))
          }
        },
      )
    },
    [itemId],
  )

  const flush = useCallback(
    (keepalive = false): Promise<void> => {
      if (timer.current) {
        clearTimeout(timer.current)
        timer.current = null
      }
      const p = latest.current
      if (!p || itemId <= 0 || !p.locator || held.current) return Promise.resolve()
      const key = keyOf(p)
      if (key === saved.current) return Promise.resolve()
      const before = saved.current
      saved.current = key
      const f = Math.min(1, Math.max(0, p.fraction || 0))
      // queued until the server has it: read without the server, it goes out later
      const cond = seen.current
      const at = rememberProgress({ itemId, locator: p.locator, fraction: f, ...(cond ? { ifUpdatedAt: cond.updatedAt } : {}) })
      const run = () => send(p, at, before, keepalive)
      const sent = cond && sending.current ? sending.current.then(run) : run()
      sending.current = sent
      void sent.finally(() => {
        if (sending.current === sent) sending.current = null
      })
      return sent
    },
    [itemId, send],
  )

  const locator = pos?.locator
  const fraction = pos?.fraction
  useEffect(() => {
    if (!locator) return
    if (timer.current) clearTimeout(timer.current)
    timer.current = setTimeout(() => void flush(false), SAVE_DEBOUNCE_MS)
  }, [locator, fraction, flush])

  /** Asks where the book is now (the server says nothing of places by itself). */
  const catchUp = useCallback(() => {
    const cond = seen.current
    if (!cond || itemId <= 0 || held.current || asking.current || !remote.current) return
    const here = latest.current && keyOf(latest.current)
    asking.current = true
    void getProgress(itemId)
      .then(
        (there) => {
          // a save of this reader's answered meanwhile: that is newer
          if (!there || seen.current !== cond || held.current) return
          const now: Seen = { updatedAt: there.updatedAt ?? '', locator: there.locator }
          if (now.updatedAt === cond.updatedAt) return
          const mine = latest.current
          if (mine && mine.locator === now.locator) {
            // sent without an answer, and it did arrive
            saved.current = keyOf(mine)
          } else if (now.locator !== cond.locator && now.locator) {
            // moved here since (or a save is on its way): stay, the next save is refused and learns of that place
            const key = mine && keyOf(mine)
            if (sending.current || key !== here || (key && key !== saved.current)) return
            const to = { locator: now.locator, fraction: there.fraction }
            if (!remote.current?.(to)) return
            latest.current = null
            saved.current = keyOf(to)
          }
          seen.current = now
        },
        () => {}, // no server: ask again next time
      )
      .finally(() => {
        asking.current = false
      })
  }, [itemId])

  useEffect(() => {
    const onHide = () => void flush(true)
    const onVisibility = () => {
      if (document.visibilityState === 'hidden') void flush(true)
      else catchUp()
    }
    window.addEventListener('pagehide', onHide)
    window.addEventListener('focus', catchUp)
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      window.removeEventListener('pagehide', onHide)
      window.removeEventListener('focus', catchUp)
      document.removeEventListener('visibilitychange', onVisibility)
      void flush(true)
    }
  }, [flush, catchUp])

  const hold = useCallback(
    (on: boolean) => {
      if (held.current === on) return
      held.current = on
      // released where the reader moved on to: saved as usual
      if (!on && latest.current) {
        if (timer.current) clearTimeout(timer.current)
        timer.current = setTimeout(() => void flush(false), SAVE_DEBOUNCE_MS)
      }
    },
    [flush],
  )

  return useMemo(() => Object.assign((k?: boolean) => flush(k), { flush, error, hold }), [flush, error, hold])
}
