// The media optimizer's API (internal/api/optimize_handlers.go, admin): its
// settings, what a request would save, the jobs and their undo.
import { qs, request } from './client'

export type OptimizeQuality = 'high' | 'balanced' | 'compact'
export type OptimizeMP3 = '320' | 'v0' | '256'

/** A time of day on some weekdays (0 is Sunday) in which the worker may encode; `to` at or before `from` runs overnight. */
export interface OptimizeWindow {
  days: number[]
  /** "HH:MM", in the server's time zone */
  from: string
  to: string
}

export interface OptimizeSettings {
  video: { maxHeight: number; hevc: boolean; quality: OptimizeQuality }
  music: { lossless: boolean; mp3: OptimizeMP3 }
  auto: boolean
  /** The server's watermark: never sent by the app (the server ignores it). */
  autoSince: number
  minSavingPct: number
  keepDays: number
  freeFloorPct: number
  schedule: { mode: 'now' | 'windows'; windows: OptimizeWindow[] }
}

export interface OptimizeTotals {
  /** bytes saved by the jobs whose original is gone: the only space that is really free */
  freed: number
  /** bytes of originals still kept (what deleting them gives back) */
  pendingOriginals: number
  /** the saving of the jobs whose original is still kept: it is freed when the purge takes the original */
  pendingSaving: number
  nextPurge: string | null
  queued: number
}

export type OptimizeEncoder = 'qsv' | 'vaapi' | 'software'

/** GET /api/settings/optimize. */
export interface OptimizeView {
  settings: OptimizeSettings
  encoder: OptimizeEncoder
  /** the zone the schedule's times are in (the server process's): its IANA name, "" when the server knows none */
  timeZone: string
  /** that zone's offset from UTC now, "UTC+1" or "UTC+5:30" */
  utcOffset: string
  totals: OptimizeTotals
}

/** What a request is about: the whole library, files, or items (an item stands for its files and those of the items below it). */
export interface OptimizeScope {
  library?: boolean
  fileIds?: number[]
  itemIds?: number[]
}

/** The choice made in the sheet for one kind of file; the fields of the other kind stay zero. */
export interface OptimizeParams {
  kind: 'video' | 'audio'
  maxHeight: number
  hevc: boolean
  quality: OptimizeQuality | ''
  mp3: OptimizeMP3 | ''
}

export interface OptimizeRequest {
  scope: OptimizeScope
  params?: OptimizeParams
  now?: boolean
}

export interface OptimizeEstimate {
  files: number
  bytes: number
  estBytes: number
  /** how many files were left out, by reason code (optimize.skip.<code>) */
  skipped: Record<string, number>
}

export type OptimizeJobState = 'queued' | 'running' | 'swapping' | 'done' | 'failed' | 'skipped' | 'reverted' | 'cancelled'

export interface OptimizeJob {
  id: number
  fileId: number
  title: string
  source: string
  state: OptimizeJobState
  /** a code of optimize.skip.<code>, or '' */
  reason: string
  sizeBefore: number
  sizeAfter: number
  estAfter: number
  createdAt: string
  finishedAt: string | null
  origUntil: string | null
  canRevert: boolean
  error: string
}

export interface OptimizeJobs {
  jobs: OptimizeJob[]
  totals: OptimizeTotals
}

/** The codes the server answers a job action with (409): `optimize.error.<code>` says each. */
export const OPTIMIZE_CONFLICTS = ['original_gone', 'not_latest', 'not_cancellable', 'not_retryable', 'nothing_to_queue'] as const

export const getOptimize = (signal?: AbortSignal) => request<OptimizeView>('GET', '/api/settings/optimize', undefined, signal)
export const saveOptimize = (s: OptimizeSettings) => request<OptimizeSettings>('PUT', '/api/settings/optimize', s)
export const estimateOptimize = (r: OptimizeRequest, signal?: AbortSignal) => request<OptimizeEstimate>('POST', '/api/admin/optimize/estimate', r, signal)
export const enqueueOptimize = (r: OptimizeRequest) => request<{ queued: number }>('POST', '/api/admin/optimize/jobs', r)
export const listOptimizeJobs = (q: { state?: string; fileIds?: number[]; limit?: number; offset?: number } = {}, signal?: AbortSignal) =>
  request<OptimizeJobs>('GET', `/api/admin/optimize/jobs${qs({ state: q.state, fileIds: q.fileIds?.join(','), limit: q.limit, offset: q.offset })}`, undefined, signal)
export const revertOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/revert`)
export const cancelOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/cancel`)
export const retryOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/retry`)
export const deleteOptimizeOriginals = () => request<{ freed: number }>('POST', '/api/admin/optimize/originals/delete')
