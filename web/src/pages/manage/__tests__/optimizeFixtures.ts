// What GET /api/settings/optimize and the jobs answer, for the optimizer's screens' tests.
import { vi } from 'vitest'
import type { OptimizeJob, OptimizeSettings, OptimizeView } from '../../../api/optimize'

export const GB = 2 ** 30

export const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

export const defaults = (): OptimizeSettings => ({
  video: { maxHeight: 0, hevc: false, quality: 'balanced' },
  music: { lossless: false, mp3: '320' },
  auto: false,
  autoSince: 0,
  minSavingPct: 15,
  keepDays: 7,
  freeFloorPct: 10,
  schedule: { mode: 'now', windows: [] },
})

export const view = (patch: Partial<OptimizeView> = {}): OptimizeView => ({
  settings: defaults(),
  encoder: 'qsv',
  timeZone: 'Europe/Berlin',
  utcOffset: 'UTC+1',
  totals: { freed: 0, pendingOriginals: 0, pendingSaving: 0, nextPurge: null, queued: 0 },
  ...patch,
})

export const job = (patch: Partial<OptimizeJob> = {}): OptimizeJob => ({
  id: 1, fileId: 5, title: 'Дюна', source: 'manual', state: 'done', reason: '', sizeBefore: 4 * GB, sizeAfter: 2 * GB, estAfter: 2 * GB,
  createdAt: '2026-11-27T10:00:00Z', finishedAt: '2026-11-27T12:00:00Z', origUntil: '2026-12-04T12:00:00Z', canRevert: true, error: '', ...patch,
})

export interface Call {
  method: string
  path: string
  body: unknown
}

/** Stubs fetch: `answer` gives the response for a call (undefined: an empty object); every call is recorded. */
export function stubFetch(answer: (c: Call) => Response | undefined) {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const u = new URL(String(input), 'http://x')
      const c: Call = { method: init?.method ?? 'GET', path: u.pathname + u.search, body: init?.body ? JSON.parse(String(init.body)) : undefined }
      calls.push(c)
      return answer(c) ?? json({})
    }),
  )
  return calls
}
