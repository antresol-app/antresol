// The media optimizer's API (internal/api/optimize_handlers.go, admin): its
// settings, what a request would save, the jobs and their undo.
import type { InheritableSchedule, ServerZone } from '../components/schedule/ScheduleWindowsEditor'
import { qs, request } from './client'

export type OptimizeQuality = 'high' | 'balanced' | 'compact'
export type OptimizeMP3 = '320' | 'v0' | '256'
/** «Дорожки» of the audio rule: every track, or one Russian and one in the original language */
export type OptimizeTracks = 'all' | 'ru_orig'

/** «Режим сжатия»: one file at a time with its probes one after another, its probes side by side, or several files at once */
export type OptimizePace = 'background' | 'normal' | 'fast'

export interface OptimizeSettings {
  video: { maxHeight: number; hevc: boolean; quality: OptimizeQuality }
  music: { lossless: boolean; mp3: OptimizeMP3 }
  /** «Сжимать тяжёлый звук» of videos: lossless and full-rate DTS tracks to E-AC-3; absent from a server that predates it */
  audio?: { slim: boolean; tracks: OptimizeTracks }
  /** new files are compressed whenever nobody watches («Сразу после загрузки») */
  auto: boolean
  /** the optimizer queues the library's suggestions itself, once a day at most */
  autoLibrary: boolean
  /** when the library's files may be compressed: the shared window of the heavy tasks (inherit), any time nobody watches (now), or windows of its own */
  when: InheritableSchedule
  /** The server's watermark: never sent by the app (the server ignores it). */
  autoSince: number
  minSavingPct: number
  keepDays: number
  freeFloorPct: number
  /** absent from a server that predates it (one file at a time); the server takes an empty one as normal */
  pace?: OptimizePace
  /** how many files the fast pace takes at once, 2–4; kept while another pace is chosen */
  parallel?: number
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

/** One disk of the library (GET /api/admin/optimize/savings): how full it is and what compression saved on it. */
export interface OptimizeDiskSavings {
  /** the library's video and music folders on the disk */
  roots: string[]
  total: number
  used: number
  /** what the disk has free now (total − used) */
  free: number
  /** what the finished jobs of the disk's folders saved, never cut to the room there is: used + saved may be more than total */
  saved: number
}

/** GET /api/admin/optimize/savings: what compression gave back, in all and per disk. */
export interface OptimizeSavings {
  disks: OptimizeDiskSavings[]
  /** the saving of the finished jobs whose original is gone */
  saved: number
  /** the saving of the jobs whose original is still kept: freed when the purge takes it */
  pending: number
  /** when the first kept original may go; null when none is kept */
  pendingDate: string | null
  /** when the last kept original may go (the same day as the first when the purges fall on one day); null when none is kept */
  pendingLastDate: string | null
  /** how many files were compressed */
  files: number
  savedLast30Days: number
  /** the last 30 days, the oldest first, with what the jobs that finished on each saved; absent from an older server */
  days?: OptimizeDaySaving[]
  /** the whole library's size as compression changed it; absent from an older server */
  library?: OptimizeLibrarySize
}

/** The library's size (GET /api/admin/optimize/savings' `library`). */
export interface OptimizeLibrarySize {
  /** what its files take now (the compressed ones at their new size); also what it takes once the kept originals are gone */
  bytes: number
  /** the originals still kept beside their compressed files */
  kept: number
  /** what the files took before they were compressed: `bytes` and the saving of every finished job whose file is still there */
  before: number
}

/** One day of GET /api/admin/optimize/savings' `days`. */
export interface OptimizeDaySaving {
  /** YYYY-MM-DD in the server's zone */
  day: string
  /** the saving of that day's jobs whose originals are gone */
  saved: number
  /** the saving of that day's jobs whose originals are still kept (freed when the purge takes them) */
  kept: number
}

export type OptimizeEncoder = 'qsv' | 'vaapi' | 'software'

/** GET /api/settings/optimize; the zone is the one the windows' times of day are in. */
export interface OptimizeView extends ServerZone {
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
  /** a video's audio rule (the settings' «Сжимать тяжёлый звук»), absent while off */
  slimAudio?: boolean
  audioTracks?: 'ru_orig'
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
  /** only the heavy audio changes («Тяжёлый звук»), the picture is copied */
  audioOnly?: boolean
  /** what the audio rule saves of the file, bytes */
  audioSaving?: number
}

/** A library file the suggestions leave out (GET /api/admin/optimize/skipped), with why. */
export interface OptimizeSkippedFile {
  fileId: number
  title: string
  show: string
  season: number
  episode: number
  kind: 'video' | 'audio'
  /** the file's size on the disk, 0 when it is not there */
  size: number
  durationMs: number
  /** what the stored media info says: codec, picture, bit/s ('' and 0 when nothing is known) */
  codec: string
  width: number
  height: number
  bitrate: number
  /** the code the file is counted under in `skipped` (optimize.skip.<code>) */
  reason: string
  /** for a file that was tried before ("tried"): how that ended (reverted, cancelled, failed, ...) */
  detail?: string
  /** an addon keeps the file and can be asked to let it go (releaseOptimize) */
  releasable?: boolean
  /** a hand pick takes it all the same: it was tried before, or saves less than the threshold */
  forcible?: boolean
}

/** A file «Отпустить» did not let go: `code` kept (nothing that keeps it can be asked), refused (`error` is the addon's words), failed (the addon did not answer), or a skip reason (optimize.skip.<code>). */
export interface OptimizeReleaseRefused {
  fileId: number
  code: string
  error?: string
}

/** What POST /api/admin/optimize/release did: the files let go, the jobs that queued, and the files that were not let go. */
export interface OptimizeReleaseResult {
  released: number
  queued: number
  refused: OptimizeReleaseRefused[]
}

export interface OptimizeSkippedList {
  /** the biggest first, at most the limit asked for */
  files: OptimizeSkippedFile[]
  /** how many files match in all, and their size */
  total: number
  bytes: number
}

export interface OptimizeSuggestions {
  /** the biggest saving first */
  files: OptimizeSuggestion[]
  /** the files left out by reason code (optimize.skip.<code>) */
  skipped: Record<string, number>
  /** the size of the files each code counts; absent from an older server */
  skippedBytes?: Record<string, number>
  bytes: number
  estBytes: number
  /** when the library may be compressed next, in the server's time ("HH:MM", the weekday when it is over a day away); absent while it may now, or when nothing would be done by itself */
  next?: { at: string; day?: number }
  videoRule: boolean
  musicRule: boolean
  /** the video rule is off: the list is what re-encoding to HEVC would give, queued by hand with `videoParams` */
  preview: boolean
  videoParams: OptimizeParams
  minSavingPct: number
}

export type OptimizeJobState = 'queued' | 'running' | 'swapping' | 'done' | 'failed' | 'skipped' | 'reverted' | 'cancelled'

/** What a job's picture was measured at: likeness to the source (SSIM, 0–1) over the windows checked. */
export interface OptimizeJobQuality {
  /** the quality choice it was judged by: high, balanced or compact */
  tier: string
  /** the encoder's quality mode, and the value the search settled on */
  mode: string
  value: number
  /** the mean over the windows, and the worst window with where it starts (ms into the file) */
  ssim: number
  worstSsim: number
  worstAtMs: number
  /** the worst 5th-percentile frame, the worst dark window with its shadows lifted, and the other measures */
  worstP5: number
  worstLift: number
  xpsnr: number
  vmaf: number
  /** how many windows were checked */
  windows: number
  /** how much the result's 30 s stretch that grew the most is bigger than the source's (0.118: +11.8 %); absent when none grew */
  maxSceneOver?: number
}

/** The stages of a running job: reading the file to pick scenes, encoding and measuring samples to choose the quality, the encode, checking the result. */
export type OptimizePhase = 'scan' | 'probe' | 'encode' | 'verify'

export interface OptimizeJob {
  id: number
  fileId: number
  title: string
  /** an episode's show and numbers; absent for anything else, and from an older server */
  show?: string
  season?: number
  episode?: number
  source: string
  state: OptimizeJobState
  /** a code of optimize.skip.<code>, or '' */
  reason: string
  sizeBefore: number
  sizeAfter: number
  estAfter: number
  /** estAfter is the job's own (its probes measured it, it encodes, or it is music or audio only), not the rough prior a queued video starts with; absent from an older server */
  estProbed?: boolean
  createdAt: string
  finishedAt: string | null
  origUntil: string | null
  canRevert: boolean
  /** a newer job of the same file exists: retrying this one has nothing to add */
  superseded?: boolean
  error: string
  startedAt: string | null
  /** how far the encode is, in percent, while it runs; else 0 */
  progress: number
  /** the seconds it still needs at the pace so far, 0 while not known */
  eta: number
  /** the stage a running job is in; absent otherwise, and from an older server */
  phase?: OptimizePhase
  /** how far that stage is, 0–100; present with phase */
  phaseProgress?: number
  /** a job that is not over: its file as a suggestion tells it, with the job's own choice */
  file?: OptimizeSuggestion
  /** how well the picture was kept; absent for a job that was not measured (an old one, music, audio only) */
  quality?: OptimizeJobQuality
}

/**
 * The queue's run (state=active only): the jobs queued since the queue was last empty. Cancelled jobs are not counted;
 * `done` counts the compressed ones, `left` the ones still queued or being worked on; `bytes` and `leftBytes` are the
 * files' sizes before, of all and of those left.
 */
export interface OptimizeRun {
  since: string
  total: number
  done: number
  skipped: number
  failed: number
  left: number
  bytes: number
  leftBytes: number
}

export interface OptimizeJobs {
  jobs: OptimizeJob[]
  totals: OptimizeTotals
  /** with state=active: the run, null when nothing is to do; absent from an older server */
  run?: OptimizeRun | null
  /** with state=over (the history): how many jobs ended each way, by state; absent from an older server */
  counts?: Partial<Record<OptimizeJobState, number>>
}

/** The codes the server answers a job action with (409): `optimize.error.<code>` says each. */
export const OPTIMIZE_CONFLICTS = ['original_gone', 'not_latest', 'not_cancellable', 'not_retryable', 'nothing_to_queue', 'name_taken'] as const

export const getOptimize = (signal?: AbortSignal) => request<OptimizeView>('GET', '/api/settings/optimize', undefined, signal)
export const saveOptimize = (s: OptimizeSettings) => request<OptimizeSettings>('PUT', '/api/settings/optimize', s)
export const estimateOptimize = (r: OptimizeRequest, signal?: AbortSignal) => request<OptimizeEstimate>('POST', '/api/admin/optimize/estimate', r, signal)
export const getOptimizeSuggestions = (signal?: AbortSignal) => request<OptimizeSuggestions>('GET', '/api/admin/optimize/suggestions', undefined, signal)
/** The files left out under the reason codes (none: any), the biggest first. */
export const getOptimizeSkipped = (reasons: string[], limit?: number, signal?: AbortSignal) =>
  request<OptimizeSkippedList>('GET', `/api/admin/optimize/skipped${qs({ reasons: reasons.join(','), limit })}`, undefined, signal)
export const getOptimizeSavings = (signal?: AbortSignal) => request<OptimizeSavings>('GET', '/api/admin/optimize/savings', undefined, signal)
export const enqueueOptimize = (r: OptimizeRequest) => request<{ queued: number }>('POST', '/api/admin/optimize/jobs', r)
/** Asks the addons that keep the files to let them go, then queues the files let go as a hand pick. */
export const releaseOptimize = (fileIds: number[], params?: OptimizeParams) => request<OptimizeReleaseResult>('POST', '/api/admin/optimize/release', { fileIds, params })
/** `state` is a job state, or "active" for the jobs that are not over: the running ones, then the queue in its order. */
export const listOptimizeJobs = (q: { state?: string; fileIds?: number[]; limit?: number; offset?: number } = {}, signal?: AbortSignal) =>
  request<OptimizeJobs>('GET', `/api/admin/optimize/jobs${qs({ state: q.state, fileIds: q.fileIds?.join(','), limit: q.limit, offset: q.offset })}`, undefined, signal)
export const revertOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/revert`)
export const cancelOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/cancel`)
export const retryOptimizeJob = (id: number) => request<void>('POST', `/api/admin/optimize/jobs/${id}/retry`)
export const deleteOptimizeOriginals = () => request<{ freed: number }>('POST', '/api/admin/optimize/originals/delete')
