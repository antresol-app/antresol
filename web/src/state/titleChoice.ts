// What the profile chose by hand for one title, on this device: an offer's row
// or a way of «Смотреть ▾», the last one of the two. It wins over the server's
// ranking; a start the ranking made is never stored. Plain localStorage (a
// failure just means «not remembered»), the newest titles kept.
import type { RankedOffer } from '../api/types'
import type { WayId } from './watchWay'

/**
 * An offer's row as it is recognised again: a ref is opaque and may name one
 * episode, so it is the addon, its way, the sound and the picture.
 */
export interface OfferChoice {
  addonId: string
  way: string
  voice: string
  class: number
  dynamic: '' | 'hdr' | 'dv'
}

export type TitleChoice = { offer: OfferChoice; way?: never } | { way: WayId; offer?: never }

const PREFIX = 'antresol.titleChoice.'
export const MAX_TITLE_CHOICES = 200

type Entry = [string, TitleChoice]

const titleKey = (kind: string, tmdbId: number) => `${kind}:${tmdbId}`

function load(profileId: number): Entry[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(PREFIX + profileId) ?? '[]')
    return Array.isArray(v) ? (v.filter((e) => Array.isArray(e) && typeof e[0] === 'string' && e[1] && typeof e[1] === 'object') as Entry[]) : []
  } catch {
    return []
  }
}

function save(profileId: number, entries: Entry[]) {
  try {
    localStorage.setItem(PREFIX + profileId, JSON.stringify(entries.slice(-MAX_TITLE_CHOICES)))
  } catch {
    /* private mode or blocked storage */
  }
}

export function readTitleChoice(profileId: number, kind: string, tmdbId: number): TitleChoice | null {
  const k = titleKey(kind, tmdbId)
  return load(profileId).find((e) => e[0] === k)?.[1] ?? null
}

/** null: forget it. */
export function writeTitleChoice(profileId: number, kind: string, tmdbId: number, choice: TitleChoice | null) {
  const k = titleKey(kind, tmdbId)
  const rest = load(profileId).filter((e) => e[0] !== k)
  save(profileId, choice ? [...rest, [k, choice]] : rest)
}

const soundOf = (o: RankedOffer) => o.voice || o.studio || [o.voiceLang, o.dub, o.original ? 'original' : ''].filter(Boolean).join(' ')

export function offerChoice(o: RankedOffer): OfferChoice {
  return { addonId: o.addonId, way: o.way, voice: soundOf(o), class: o.class, dynamic: o.dv ? 'dv' : o.hdr ? 'hdr' : '' }
}

/** The offer among `list` that is the chosen row: the same picture first, else the same sound of that addon. */
export function findOffer(list: RankedOffer[], c: OfferChoice): RankedOffer | undefined {
  const same = list.filter((o) => o.addonId === c.addonId && o.way === c.way && soundOf(o) === c.voice)
  return same.find((o) => o.class === c.class && offerChoice(o).dynamic === c.dynamic) ?? same[0]
}
