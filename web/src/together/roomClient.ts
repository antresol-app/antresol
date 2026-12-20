// The voice room of a session: the one module that imports the voice client library, and only the player loads it
// (a dynamic import from useTogether; scripts/lazy-player.mjs keeps the player out of the first load).
//
// It joins the room, carries the data channel's messages (protocol.ts), turns this device's microphone on and off
// (only when asked: the room is usable before the microphone's prompt is answered), plays the others' voices and
// reads their level (RMS of the incoming track, not the server's active-speaker news: that lags by ~300 ms) for the
// film's ducking.
import { ConnectionState, Room, RoomEvent, Track, type LocalTrack, type RemoteParticipant, type RemoteTrack } from 'livekit-client'
import { BALANCE_DEFAULT, elementVoiceVolume } from './balance'
import { decodeMessage, encodeMessage, type TogetherMessage } from './protocol'
import { compact, device, DIAG_EVERY_MS, inbound, outbound, selectedPair, type InboundTotals, type VoiceDiag, type VoiceDiagIn } from './voiceDiag'

/** How often the voices' levels are read (ms). */
const LEVEL_EVERY_MS = 50

export type RoomLink = 'connected' | 'reconnecting' | 'disconnected'

export interface RoomHandlers {
  /** A message of the data channel; `name` is the sender's profile name (the token carries it), `identity` its room identity (both empty while the room does not list the sender yet). */
  onMessage: (m: TogetherMessage, from: { identity: string; name: string }) => void
  /** Levels (RMS, 0..1) of this device's microphone and of each other voice by room identity; every LEVEL_EVERY_MS. */
  onLevels: (self: number, others: Record<string, number>) => void
  /** Who else is in the room now (profile names, identities). */
  onParticipants: (others: { identity: string; name: string }[]) => void
  onLink: (s: RoomLink) => void
  /** The voice's diagnostics (voiceDiag.ts), every DIAG_EVERY_MS while the room is joined; absent: none are read. */
  onDiag?: (d: VoiceDiag) => void
  /** The balance (balance.ts) the voices start at; absent: the default. */
  balance?: number
}

export interface RoomHandle {
  /** Sends a message; false when it did not go (the room is not connected). */
  send: (m: TogetherMessage) => boolean
  /** Turns the microphone on or off; false when it could not be turned on (not allowed, none). */
  setMic: (on: boolean) => Promise<boolean>
  /** The viewer moved the balance slider: the others' voices take the new gain at once (no reconnect). */
  setBalance: (b: number) => void
  disconnect: () => void
}

/** Reads the level of one audio track off the page's audio graph (nothing is played from here). */
class Meter {
  private readonly node: AnalyserNode
  private readonly source: MediaStreamAudioSourceNode
  private readonly buf: Float32Array<ArrayBuffer>

  constructor(ctx: AudioContext, track: MediaStreamTrack) {
    this.source = ctx.createMediaStreamSource(new MediaStream([track]))
    this.node = ctx.createAnalyser()
    this.node.fftSize = 1024
    this.buf = new Float32Array(this.node.fftSize)
    this.source.connect(this.node)
  }

  read(): number {
    this.node.getFloatTimeDomainData(this.buf)
    let sum = 0
    for (const v of this.buf) sum += v * v
    return Math.sqrt(sum / this.buf.length)
  }

  close() {
    this.source.disconnect()
  }
}

/**
 * Joins the room at `url` (the address under this server) with the token a join gave. Resolves as soon as the room is
 * joined, with the microphone still off: the caller asks for it (`setMic`) and the browser's prompt may stay open
 * for as long as it likes without holding the data channel back.
 */
export async function connectRoom(url: string, token: string, h: RoomHandlers): Promise<RoomHandle> {
  const room = new Room({
    adaptiveStream: false,
    dynacast: false,
    // the browser's own echo cancelling, noise and level control: the film's sound comes out of the same speakers
    audioCaptureDefaults: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
  })
  // the page's audio graph only measures (the meters); it plays nothing
  const ctx = new AudioContext()
  // the voices play through their media elements, at the balance's volume: Chrome cancels the echo only of a remote
  // voice an element plays (balance.ts)
  let volume = elementVoiceVolume(h.balance ?? BALANCE_DEFAULT)
  const elements = new Map<string, HTMLMediaElement>() // by track sid
  const speakers = document.createElement('div')
  speakers.hidden = true
  document.body.appendChild(speakers)
  const meters = new Map<string, Meter>() // by track sid
  const owner = new Map<string, string>() // track sid → room identity
  const voices = new Map<string, RemoteTrack>() // by track sid: their receivers' stats
  const totals = new Map<string, InboundTotals>() // by track sid: the last report's counters
  let selfMeter: Meter | undefined
  let micTrack: LocalTrack | undefined

  const others = (): RemoteParticipant[] => [...room.remoteParticipants.values()]
  const announce = () => h.onParticipants(others().map((p) => ({ identity: p.identity, name: p.name ?? '' })))

  const dropTrack = (sid: string) => {
    elements.delete(sid)
    meters.get(sid)?.close()
    meters.delete(sid)
    owner.delete(sid)
    voices.delete(sid)
    totals.delete(sid)
  }
  room
    .on(RoomEvent.TrackSubscribed, (track: RemoteTrack, _pub, p) => {
      if (track.kind !== Track.Kind.Audio) return
      const key = track.sid ?? p.identity
      // an element in the page plays the voice (and, in Chrome, only then feeds it to the meter)
      const el = track.attach()
      el.muted = false
      el.volume = volume
      speakers.appendChild(el)
      elements.set(key, el)
      meters.set(key, new Meter(ctx, track.mediaStreamTrack))
      owner.set(key, p.identity)
      voices.set(key, track)
    })
    .on(RoomEvent.TrackUnsubscribed, (track: RemoteTrack) => {
      track.detach().forEach((el) => el.remove())
      dropTrack(track.sid ?? '')
    })
    .on(RoomEvent.ParticipantConnected, announce)
    .on(RoomEvent.ParticipantDisconnected, announce)
    .on(RoomEvent.DataReceived, (payload, p) => {
      // data of a device that has only just joined can come before the room lists it (no `p`): heard all the same
      const m = decodeMessage(payload)
      if (m) h.onMessage(m, { identity: p?.identity ?? '', name: p?.name ?? '' })
    })
    .on(RoomEvent.Reconnecting, () => h.onLink('reconnecting'))
    .on(RoomEvent.Reconnected, () => h.onLink('connected'))
    .on(RoomEvent.Disconnected, () => h.onLink('disconnected'))

  // a browser starts no sound before a tap: the first one in the page does
  const wake = () => {
    void ctx.resume()
    void room.startAudio().catch(() => undefined)
  }
  document.addEventListener('pointerdown', wake)
  document.addEventListener('keydown', wake)

  const timer = window.setInterval(() => {
    const byIdentity: Record<string, number> = {}
    for (const [sid, m] of meters) {
      const who = owner.get(sid) ?? ''
      byIdentity[who] = Math.max(byIdentity[who] ?? 0, m.read())
    }
    h.onLevels(selfMeter?.read() ?? 0, byIdentity)
  }, LEVEL_EVERY_MS)

  // the stats of the voices' receivers (the subscriber's connection) and of the microphone's sender
  const readDiag = async (): Promise<VoiceDiag> => {
    const now = Date.now()
    const ins: VoiceDiagIn[] = []
    let pair: ReturnType<typeof selectedPair> = {}
    for (const [sid, track] of voices) {
      if (ins.length >= 3) break
      const r = await track.getRTCStatsReport().catch(() => undefined)
      if (!r) continue
      const got = inbound(r, totals.get(sid), now)
      if (!got) continue
      totals.set(sid, got.totals)
      ins.push(compact(got.voice))
      if (!pair.cand) pair = selectedPair(r)
    }
    const r = await micTrack?.getRTCStatsReport().catch(() => undefined)
    const out = r ? outbound(r) : {}
    if (r && !pair.cand) pair = selectedPair(r)
    return compact({ platform: 'web' as const, ...device(ctx, micTrack?.mediaStreamTrack), ...pair, ...out, voices: ins })
  }
  let diagBusy = false
  const diagTimer = h.onDiag
    ? window.setInterval(() => {
        if (diagBusy || room.state !== ConnectionState.Connected) return
        diagBusy = true
        void readDiag()
          .then((d) => h.onDiag?.(d))
          .catch(() => undefined)
          .finally(() => (diagBusy = false))
      }, DIAG_EVERY_MS)
    : undefined

  const setMic = async (on: boolean): Promise<boolean> => {
    // a press is a tap: the page's audio may start now (Safari keeps it suspended until one)
    void ctx.resume().catch(() => undefined)
    if (room.state !== ConnectionState.Connected) return false
    try {
      const pub = await room.localParticipant.setMicrophoneEnabled(on)
      selfMeter?.close()
      selfMeter = undefined
      micTrack = on ? pub?.track : undefined
      const track = pub?.track?.mediaStreamTrack
      if (on && track) selfMeter = new Meter(ctx, track)
      return on ? Boolean(pub) : true
    } catch {
      return false
    }
  }

  let closed = false
  const disconnect = () => {
    if (closed) return
    closed = true
    window.clearInterval(timer)
    if (diagTimer !== undefined) window.clearInterval(diagTimer)
    document.removeEventListener('pointerdown', wake)
    document.removeEventListener('keydown', wake)
    void room.disconnect()
    meters.forEach((m) => m.close())
    meters.clear()
    elements.clear()
    selfMeter?.close()
    speakers.remove()
    void ctx.close().catch(() => undefined)
  }

  try {
    await room.connect(url, token)
  } catch (e) {
    disconnect()
    throw e
  }
  h.onLink('connected')
  announce()
  return {
    setMic,
    setBalance: (b) => {
      volume = elementVoiceVolume(b)
      for (const el of elements.values()) el.volume = volume
    },
    disconnect,
    send: (m) => {
      if (closed || room.state !== ConnectionState.Connected) return false
      void room.localParticipant.publishData(new TextEncoder().encode(encodeMessage(m)), { reliable: true }).catch(() => undefined)
      return true
    },
  }
}
