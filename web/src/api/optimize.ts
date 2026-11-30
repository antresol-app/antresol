// The media optimizer's API (internal/api/optimize_handlers.go, admin): its
// settings, what a request would save, the jobs and their undo.
import { qs, request } from './client'

export type OptimizeQuality = 'high' | 'balanced' | 'compact'
export type OptimizeMP3 = '320' | 'v0' | '256'

export interface OptimizeSettings {
  video: { maxHeight: number; hevc: boolean; quality: OptimizeQuality }
  music: { lossless: boolean; mp3: OptimizeMP3 }
  auto: boolean
  /** The server's watermark: never sent by the app (the server ignores it). */
  autoSince: number
  minSavingPct: number
  keepDays: number
  freeFloorPct: number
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
}

export interface OptimizeEstimate {
  files: number
  bytes: number
  estBytes: number
  /** how many files were left out, by reason code (optimize.skip.<code>) */
  skipped: Record<string, number>
}

/** A library file the optimizer's rules would take (GET /api/admin/optimize/suggestions): what it is and what it would become. */
export interface OptimizeSuggestion {
  fileId: number
  title: string
  /** the show of an episode, '' for a movie or a track */
  show: string
  season: number
  episode: number
  kind: 'video' | 'audio'
  size: number
  durationMs: number
  /** ffprobe's codec name: "h264", "flac" */
  codec: string
  width: number
  height: number
  /** the picture's (video) or the sound's (audio) bit/s, 0 when the probe has none */
  bitrate: number
  outHeight: number
  /** the video's bit/s after, 0 for music */
  outBitrate: number
  /** the preset: the video quality, or the MP3 choice */
  quality: string
  estBytes: number
}

export interface OptimizeSuggestions {
  /** the biggest saving first */
  files: OptimizeSuggestion[]
  /** the files left out by reason code (optimize.skip.<code>) */
  skipped: Record<string, number>
  bytes: number
  estBytes: number
  videoRule: boolean
  musicRule: boolean
  /** the video rule is off: the list is what re-encoding to HEVC would give, queued by hand with `videoParams` */
  preview: boolean
  videoParams: OptimizeParams
  minSavingPct: number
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
export const getOptimizeSuggestions = (signal?: AbortSignal) => request<OptimizeSuggestions>('GET', '/api/admin/optimize/suggestions', undefined, signal)
export const enqueueOptimize = (r: OptimizeRequest) => request<{ queued: number }>('POST', '/api/admin/optimize/jobs', r)
export const listOptimizeJobs = (q: { state?: string; fileIds?: number[]; limit?: number; offset?: number } = {}, signal?: AbortSignal) =>
  request<OptimizeJobs>('GET', `/api/admin/optimize/jobs${qs({ state: q.state, fileIds: q.fileIds?.join(','), limit: q.limit, offset: q.offset })}`, undefined, signal)
export const revertOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/revert`)
export const cancelOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/cancel`)
export const retryOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/retry`)
export const deleteOptimizeOriginals = () => request<{ freed: number }>('POST', '/api/admin/optimize/originals/delete')
