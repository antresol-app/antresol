// «Усиление диалогов»: the server's gains (internal/api/dialogue.go, admin).
import { request } from './client'

/** In dB: the speech 0…12, the rest −20…0. */
export interface DialogueGains {
  speech: number
  other: number
}

/** surround: a track with a centre channel; stereo: one whose speech a model isolates. */
export interface DialogueSettings {
  surround: DialogueGains
  stereo: DialogueGains
}

/** What the server uses until something is saved. */
export const DIALOGUE_DEFAULTS: DialogueSettings = { surround: { speech: 6, other: -6 }, stereo: { speech: 4, other: -9 } }

export const getDialogue = (signal?: AbortSignal) => request<DialogueSettings>('GET', '/api/settings/dialogue', undefined, signal)
export const saveDialogue = (s: DialogueSettings) => request<DialogueSettings>('PUT', '/api/settings/dialogue', s)
