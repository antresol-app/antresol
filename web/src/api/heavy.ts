// The heavy background tasks' queue (internal/api/heavy_handlers.go, admin):
// when the old library may be processed, and «Run Now» of a task. What each
// task waits for comes with «Задачи» (TasksView in ./types).
import type { ScheduleValue, ServerZone } from '../components/schedule/ScheduleWindowsEditor'
import { request } from './client'

/** GET and PUT /api/settings/heavy: the window, and the server's time zone its times are in. */
export interface HeavySettings extends ServerZone {
  schedule: ScheduleValue
}

/** What a heavy task does now. */
export interface TaskQueue {
  /** running, waiting for its turn, for the window to open, or paused while someone watches; absent: no job in the queue */
  state?: 'running' | 'queued' | 'window' | 'playback'
  /** state window: when it opens next, "HH:MM" in the server's time zone */
  startsAt?: string
  /** that day's weekday (0 is Sunday) when it is more than a day away */
  startsDay?: number
  /** under «Run Now» */
  urgent?: boolean
}

export const getHeavy = (signal?: AbortSignal) => request<HeavySettings>('GET', '/api/settings/heavy', undefined, signal)
export const saveHeavy = (schedule: ScheduleValue) => request<HeavySettings>('PUT', '/api/settings/heavy', { schedule })
/** «Run Now»: the task's work goes before the rest of the queue until returned or its pass ends; tasks run now take turns in the order pressed. */
export const runTaskNow = (id: string) => request<void>('POST', `/api/admin/tasks/${encodeURIComponent(id)}/run`)
/** «Back to Schedule». */
export const returnTask = (id: string) => request<void>('DELETE', `/api/admin/tasks/${encodeURIComponent(id)}/run`)
