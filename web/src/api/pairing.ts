// Sign-in on a TV by QR code: the signed-in side (the page /pair?code=…).
// The TV's own calls (start, poll) are in the apps, not here.
import { request } from './client'
import type { AvatarId } from './types'

/** A profile the phone may offer for the TV (the server's `choices`). */
export type PairChoice = {
  id: number
  name: string
  avatar: AvatarId
  photo?: string
  /** self: the caller; family: a Family; profile: any other (an admin's list) */
  kind: 'self' | 'family' | 'profile'
  isKid?: boolean
  /** a Family's members, shown to an admin and to an adult member */
  members?: string[]
  /** the caller may not pick it; `reason` is the server's key, `note` its words in the caller's language */
  disabled?: boolean
  reason?: string
  note?: string
}

/** The profile a request is bound to (a TV that is already signed in switches profile). */
export type PairTarget = {
  id: number
  name: string
  avatar: AvatarId
  photo?: string
  isFamily: boolean
  isKid: boolean
  hasPassword: boolean
}

export interface PairingRequest {
  code: string
  device: { name: string; model: string; version: string }
  /** the TV asked from outside the home network */
  remote: boolean
  createdAt: string
  expiresAt: string
  /** a request bound to a profile: nothing else can be picked (absent from an older server, and from an unbound request) */
  target?: PairTarget
  /** what the caller may pick, with the reason for what it may not (absent from an older server) */
  choices?: PairChoice[]
  /** the id of the choice to offer first */
  selected?: number
  /** the one-time «create a Family» hint: for an admin, to ask an admin, or none */
  hint?: '' | 'create' | 'ask-admin'
}

export const lookupPairing = (code: string) => request<PairingRequest>('POST', '/api/auth/pair/lookup', { code })
/** userId: the profile the TV signs in to (an admin may pick any; 0 or none: the caller's). */
export const approvePairing = (code: string, userId?: number) =>
  request<{ ok: true; userId: number }>('POST', '/api/auth/pair/approve', { code, userId: userId ?? 0 })
export const denyPairing = (code: string) => request<void>('POST', '/api/auth/pair/deny', { code })
/** The hint was shown: the server does not tell it again to this profile. */
export const markPairHintSeen = () => request<void>('POST', '/api/auth/pair/hint-seen')
