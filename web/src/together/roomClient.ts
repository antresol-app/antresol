// The voice room of a session: the one module that imports the voice client library, and only the player loads it
// (a dynamic import from useTogether; scripts/lazy-player.mjs keeps the player out of the first load).
//
// It joins the room, carries the data channel's messages (protocol.ts), turns this device's microphone on and off,
// plays the others' voices and reads their level (RMS of the incoming track, not the server's active-speaker
// news: that lags by ~300 ms) for the film's ducking.
import { ConnectionState, Room, RoomEvent, Track, type RemoteParticipant, type RemoteTrack } from 'livekit-client'
import { decodeMessage, encodeMessage, type TogetherMessage } from './protocol'

/** How often the voices' levels are read (ms). */
const LEVEL_EVERY_MS = 50

export type RoomLink = 'connected' | 'reconnecting' | 'disconnected'

export interface RoomHandlers {
  /** A message of the data channel; `name` is the sender's profile name (the token carries it), `identity` its room identity. */
  onMessage: (m: TogetherMessage, from: { identity: string; name: string }) => void
  /** Levels (RMS, 0..1) of this device's microphone and of each other voice by profile name; every LEVEL_EVERY_MS. */
  onLevels: (self: number, others: Record<string, number>) => void
  /** Who else is in the room now (profile names, identities). */
  onParticipants: (others: { identity: string; name: string }[]) => void
  onLink: (s: RoomLink) => void
}

export interface RoomHandle {
  send: (m: TogetherMessage) => void
  /** Turns the microphone on or off; false when it could not be turned on (not allowed, none). */
  setMic: (on: boolean) => Promise<boolean>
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
 * Joins the room at `url` (the address under this server) with the token a join gave, and turns the microphone on
 * unless `mic` is false. Resolves once connected; `micOn` says whether the microphone is on (false when it was
 * refused: the session goes on without it).
 */
export async function connectRoom(url: string, token: string, h: RoomHandlers, mic = true): Promise<RoomHandle & { micOn: boolean }> {
  const room = new Room({
    adaptiveStream: false,
    dynacast: false,
    // the browser's own echo cancelling, noise and level control: the film's sound comes out of the same speakers
    audioCaptureDefaults: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
  })
  const ctx = new AudioContext()
  const speakers = document.createElement('div')
  speakers.hidden = true
  document.body.appendChild(speakers)
  const meters = new Map<string, Meter>() // by track sid
  const owner = new Map<string, string>() // track sid → profile name
  let selfMeter: Meter | undefined

  const others = (): RemoteParticipant[] => [...room.remoteParticipants.values()]
  const announce = () => h.onParticipants(others().map((p) => ({ identity: p.identity, name: p.name ?? '' })))

  const dropTrack = (sid: string) => {
    meters.get(sid)?.close()
    meters.delete(sid)
    owner.delete(sid)
  }
  room
    .on(RoomEvent.TrackSubscribed, (track: RemoteTrack, _pub, p) => {
      if (track.kind !== Track.Kind.Audio) return
      // an element in the page: the browser plays the voice (and, in Chrome, only then feeds it to the meter)
      speakers.appendChild(track.attach())
      meters.set(track.sid ?? p.identity, new Meter(ctx, track.mediaStreamTrack))
      owner.set(track.sid ?? p.identity, p.name ?? '')
    })
    .on(RoomEvent.TrackUnsubscribed, (track: RemoteTrack) => {
      track.detach().forEach((el) => el.remove())
      dropTrack(track.sid ?? '')
    })
    .on(RoomEvent.ParticipantConnected, announce)
    .on(RoomEvent.ParticipantDisconnected, announce)
    .on(RoomEvent.DataReceived, (payload, p) => {
      const m = decodeMessage(payload)
      if (m && p) h.onMessage(m, { identity: p.identity, name: p.name ?? '' })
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
    const byName: Record<string, number> = {}
    for (const [sid, m] of meters) {
      const name = owner.get(sid) ?? ''
      byName[name] = Math.max(byName[name] ?? 0, m.read())
    }
    h.onLevels(selfMeter?.read() ?? 0, byName)
  }, LEVEL_EVERY_MS)

  const setMic = async (on: boolean): Promise<boolean> => {
    if (room.state !== ConnectionState.Connected) return false
    try {
      const pub = await room.localParticipant.setMicrophoneEnabled(on)
      selfMeter?.close()
      selfMeter = undefined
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
    document.removeEventListener('pointerdown', wake)
    document.removeEventListener('keydown', wake)
    void room.disconnect()
    meters.forEach((m) => m.close())
    meters.clear()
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
  const micOn = mic ? await setMic(true) : false
  return {
    micOn,
    setMic,
    disconnect,
    send: (m) => {
      if (closed || room.state !== ConnectionState.Connected) return
      void room.localParticipant.publishData(new TextEncoder().encode(encodeMessage(m)), { reliable: true }).catch(() => undefined)
    },
  }
}
