// «Экономия трафика»: a switch of this device (localStorage, never the
// profile or the server) for a slow connection: the video asks the server
// for at most 480p at about 2 Мбит/с whatever the quality menu says. The
// server already transcodes to such presets (`quality` of POST /api/play, `q`
// of a live channel), so only what the web asks for changes. A tiny shared
// store as state/watchWay.ts: the settings switch is at once what the player
// and its quality menu read, in this tab and, through `storage` events, in
// the others.
import { useSyncExternalStore } from 'react'
import type { ClientCaps, Quality } from '../api/types'

const KEY = 'vault.player.dataSaver'

/** The one quality the saver plays at: 480p, the server's preset of about 2 Мбит/с. */
export const DATA_SAVER_QUALITY: Quality = '480'
const DATA_SAVER_HEIGHT = 480
const DATA_SAVER_BITRATE = 2_000_000

const listeners = new Set<() => void>()

/** Is «Экономия трафика» on for this device (off when nothing is stored or storage is blocked). */
export function isDataSaverOn(): boolean {
  try {
    return localStorage.getItem(KEY) === '1'
  } catch {
    return false
  }
}

export function setDataSaver(on: boolean): void {
  try {
    if (on) localStorage.setItem(KEY, '1')
    else localStorage.removeItem(KEY)
  } catch {
    /* private mode or blocked storage: the switch just isn't remembered */
  }
  for (const l of listeners) l()
}

function subscribe(onChange: () => void): () => void {
  listeners.add(onChange)
  // another tab switched (key null: its storage was cleared)
  const onStorage = (e: StorageEvent) => {
    if (e.key === null || e.key === KEY) onChange()
  }
  window.addEventListener('storage', onStorage)
  return () => {
    listeners.delete(onChange)
    window.removeEventListener('storage', onStorage)
  }
}

/** «Экономия трафика», live: re-renders when the switch (or another tab's) changes. */
export function useDataSaver(): boolean {
  return useSyncExternalStore(subscribe, isDataSaverOn, () => false)
}

/**
 * The quality to ask the server for: what the menu chose, but with the saver
 * on «Авто», «Оригинал», 1080p and 720p are 480p (480p stays itself).
 */
export function effectiveQuality(selected: Quality, on: boolean = isDataSaverOn()): Quality {
  return on ? DATA_SAVER_QUALITY : selected
}

/** The caps to report: with the saver on, at most 480p and 2 Мбит/с (a lower cap of the browser's own stays). */
export function withDataSaver(caps: ClientCaps, on: boolean = isDataSaverOn()): ClientCaps {
  if (!on) return caps
  return {
    ...caps,
    maxHeight: Math.min(caps.maxHeight || DATA_SAVER_HEIGHT, DATA_SAVER_HEIGHT),
    maxBitrate: Math.min(caps.maxBitrate || DATA_SAVER_BITRATE, DATA_SAVER_BITRATE),
  }
}
