// What GET /api/settings/optimize and the jobs answer, for the optimizer's screens' tests.
import { vi } from 'vitest'
import type { OptimizeJob, OptimizeSavings, OptimizeSettings, OptimizeSuggestion, OptimizeSuggestions, OptimizeView } from '../../../api/optimize'

export const GB = 2 ** 30

export const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

export const defaults = (): OptimizeSettings => ({
  video: { maxHeight: 0, hevc: false, quality: 'balanced' },
  music: { lossless: false, mp3: '320' },
  audio: { slim: false, tracks: 'all' },
  auto: false,
  autoLibrary: false,
  when: { mode: 'inherit', windows: [] },
  autoSince: 0,
  minSavingPct: 15,
  keepDays: 7,
  freeFloorPct: 10,
  pace: 'normal',
  parallel: 2,
})

export const view = (patch: Partial<OptimizeView> = {}): OptimizeView => ({
  settings: defaults(),
  encoder: 'qsv',
  timeZone: 'Europe/Moscow',
  utcOffset: 'UTC+3',
  totals: { freed: 0, pendingOriginals: 0, pendingSaving: 0, nextPurge: null, queued: 0 },
  ...patch,
})

export const SAVINGS_PATH = '/api/admin/optimize/savings'

/** What GET /api/admin/optimize/savings answers: one disk, 5 GB saved, 2 GB still to come. */
export const savings = (patch: Partial<OptimizeSavings> = {}): OptimizeSavings => ({
  disks: [{ roots: ['/media/movies'], total: 100 * GB, used: 60 * GB, free: 40 * GB, saved: 5 * GB }],
  saved: 5 * GB,
  pending: 2 * GB,
  // far ahead: the clock never makes the day «скоро»
  pendingDate: '2099-12-04T12:00:00Z',
  pendingLastDate: '2099-12-04T12:00:00Z',
  files: 3,
  savedLast30Days: 5 * GB,
  ...patch,
})

export const job = (patch: Partial<OptimizeJob> = {}): OptimizeJob => ({
  id: 1, fileId: 5, title: 'Дюна', source: 'manual', state: 'done', reason: '', sizeBefore: 4 * GB, sizeAfter: 2 * GB, estAfter: 2 * GB,
  createdAt: '2026-11-27T10:00:00Z', finishedAt: '2026-11-27T12:00:00Z', origUntil: '2026-12-04T12:00:00Z', canRevert: true, error: '', startedAt: null, progress: 0, eta: 0, ...patch,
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

export const suggestion = (patch: Partial<OptimizeSuggestion> = {}): OptimizeSuggestion => ({
  fileId: 5, title: 'Дюна', show: '', season: 0, episode: 0, kind: 'video', size: 8 * GB, durationMs: 7_200_000, codec: 'h264', width: 1920, height: 1080,
  bitrate: 11_300_000, outHeight: 1080, outBitrate: 6_100_000, quality: 'balanced', estBytes: 4 * GB, ...patch,
})

export const suggestions = (patch: Partial<OptimizeSuggestions> = {}): OptimizeSuggestions => ({
  files: [suggestion()], skipped: {}, bytes: 8 * GB, estBytes: 4 * GB, videoRule: true, musicRule: true, preview: false,
  videoParams: { kind: 'video', maxHeight: 0, hevc: true, quality: 'balanced', mp3: '' }, minSavingPct: 15, ...patch,
})
