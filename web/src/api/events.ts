import { useEffect, useLayoutEffect, useRef } from 'react'
import type { ServerEvent } from './types'
import { getLanguage, subscribeLanguage } from '../i18n'

type Handler = (e: ServerEvent) => void

// One EventSource per tab, shared by every subscriber.
let source: EventSource | null = null
const handlers = new Set<Handler>()
// onEvents' handlers that asked for 'open' too
const openers = new Set<Handler>()
// request.changed (a kid's request made or answered: {id, userId}) reaches the kid and the admins; disk.warning,
// migrate.progress and import.progress reach admins only. The addons' come as addon.<id>.<name> (listenEvent).
// addons.changed (an addon's status changed: {id, status}) reaches every adult profile.
// together.invited / together.changed / together.ended ({sessionId, userIds, from?, item?}, «Смотреть вместе») reach only the profiles in userIds.
const KNOWN = ['library.updated', 'request.changed', 'disk.warning', 'migrate.progress', 'import.progress', 'addons.changed', 'together.invited', 'together.changed', 'together.ended']
// Event types added at runtime (addons: addon.<id>.<name>); kept across reconnects.
const extra = new Set<string>()

function listen(s: EventSource, t: string) {
  s.addEventListener(t, (m) => dispatch(t, (m as MessageEvent).data as string))
}

function dispatch(type: string, raw: string) {
  let data: unknown = raw
  try {
    data = JSON.parse(raw)
  } catch {
    /* plain text payload */
  }
  for (const h of handlers) h({ type, data })
}

// EventSource.CLOSED (a stub in a test has no statics)
const CLOSED = 2
const RETRY_FIRST = 5_000
const RETRY_MAX = 60_000
let retryTimer: ReturnType<typeof setTimeout> | undefined
let retryDelay = RETRY_FIRST
// events may have been missed: the stream dropped, or was closed to be opened again
let lost = false

function connect() {
  if (source || typeof EventSource === 'undefined') return
  clearTimeout(retryTimer)
  retryTimer = undefined
  // EventSource cannot send Accept-Language: the language goes in the query
  const s = new EventSource(`/api/events?lang=${getLanguage()}`)
  source = s
  s.onmessage = (m) => dispatch('message', m.data as string)
  // (re)connected: what was sent while it was away is lost, so «open» is said too; `again` tells a
  // reconnection from the first connection
  s.onopen = () => {
    retryDelay = RETRY_FIRST
    const again = lost
    lost = false
    for (const h of openers) h({ type: 'open', data: { again } })
  }
  // A dropped connection the browser retries by itself. A refused one (a proxy's 502/503/504 during a restart,
  // a 401) it gives up on for good: the source stays CLOSED, so a new one is opened here, later each time.
  s.onerror = () => {
    lost = true
    if (s === source && s.readyState === CLOSED) reconnectLater()
  }
  for (const t of KNOWN) listen(s, t)
  for (const t of extra) listen(s, t)
}

function reconnectLater() {
  source?.close()
  source = null
  if (handlers.size === 0 || retryTimer !== undefined) return
  retryTimer = setTimeout(() => {
    retryTimer = undefined
    if (handlers.size > 0) connect()
  }, retryDelay)
  retryDelay = Math.min(retryDelay * 2, RETRY_MAX)
}

function disconnect() {
  source?.close()
  source = null
  clearTimeout(retryTimer)
  retryTimer = undefined
  retryDelay = RETRY_FIRST
  lost = false
}

// A tab that comes back to the front, or a network that comes back, does not wait out the delay.
function retryNow() {
  if (source || retryTimer === undefined) return
  retryDelay = RETRY_FIRST
  connect()
}
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') retryNow()
  })
  window.addEventListener('online', retryNow)
}

// A new interface language: reconnect so event texts come in it.
subscribeLanguage(() => {
  if (!source) return
  disconnect()
  lost = true
  connect()
})

/**
 * useEvents outside React (the addon loader): `handler` hears the events of
 * `types` (and 'open', each time the stream connects, when asked for)
 * until the returned function is called.
 */
export function onEvents(handler: Handler, types: readonly string[]): () => void {
  const allow = new Set(types)
  const h: Handler = (e) => {
    if (allow.has(e.type)) handler(e)
  }
  handlers.add(h)
  if (allow.has('open')) openers.add(h)
  connect()
  return () => {
    handlers.delete(h)
    openers.delete(h)
    if (handlers.size === 0) disconnect()
  }
}

/** Delivers named events of `type` too (an SSE stream only hands over the names it is asked for). */
export function listenEvent(type: string) {
  if (KNOWN.includes(type) || extra.has(type)) return
  extra.add(type)
  if (source) listen(source, type)
}

/**
 * Subscribes to server-sent events. `types` filters by event type; omit for all
 * (an empty list is none: nothing is heard, no stream is opened for it).
 * The handler may change between renders without resubscribing.
 */
export function useEvents(handler: Handler, types?: readonly string[]) {
  const ref = useRef(handler)
  useLayoutEffect(() => {
    ref.current = handler
  })
  const key = types?.join(',') ?? ''
  const none = types !== undefined && types.length === 0
  useEffect(() => {
    if (none) return
    const allow = key ? new Set(key.split(',')) : null
    const h: Handler = (e) => {
      if (!allow || allow.has(e.type)) ref.current(e)
    }
    handlers.add(h)
    connect()
    return () => {
      handlers.delete(h)
      if (handlers.size === 0) disconnect()
    }
  }, [key, none])
}
