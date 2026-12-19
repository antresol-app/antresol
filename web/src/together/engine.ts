// One watched-together session on this device: it keeps the shared place (the server's snapshot, then the data
// channel's messages), makes the local video follow it by the rules of sync.ts, pauses it for somebody who buffers,
// ducks it for somebody who speaks, and says what the capsule and the captions show. It knows the player only
// through PlayerPort and the voice room only through RoomHandle, so the rules run without either.
//
// The rules a loop needs to be kept out of (docs: Review Focus of the plan):
// - a position is the whole title's (parts and a restarted transcode session included), from the player;
// - a client that buffers for over a second says so (`wait`), everyone holds, and when it is ready again it puts a
//   new place (its own, playing) before it says it is done, so nobody has to seek over the time the wait took;
// - the first load (a join, the next episode's mount) is not buffering: nothing is said about it to a film that is
//   under way, and the newcomer never puts its start position; it follows the server's place once it has a picture
//   (a film not started yet is waited for instead: «arrival», see reportArrival);
// - a corrective seek is made at most every SEEK_COOLDOWN_MS, and never while the video is buffering;
// - a title that has ended stays at its end (never played again, never sought back to its last half second) unless
//   the room goes somewhere else;
// - the server is the authority: a state of the same seq as the one held replaces it only from the server, a put
//   the server turned down (409) is passed on to the room as the server's own, and what was done while the server
//   could not be reached does not use up a seq: it is put again after the next sync.
import { ApiError } from '../api/client'
import type { TogetherJoin, TogetherMember, TogetherSession, TogetherState } from '../api/types'
import { estimateOffset } from './clock'
import { BALANCE_DEFAULT } from './balance'
import { DUCK_LEVEL_THRESHOLD, DUCK_REMOTE_SUSTAIN_MS, Ducker } from './ducking'
import { REACTION_MS, type Reaction, type TogetherMessage } from './protocol'
import { SYNC_BUFFER_WAIT_SEC, SYNC_IGNORE_DRIFT_SEC, SYNC_SEEK_DRIFT_SEC, SYNC_START_WITHOUT_MS, correction, expectedPosition } from './sync'
import type { RoomHandle, RoomHandlers } from './roomClient'
import type { VoiceDiag } from './voiceDiag'

/** What the engine does to the local video; VideoPlayer supplies it. */
export interface PlayerPort {
  /** The title now playing (library item id). */
  itemId: number
  /** Seconds on the whole title (all parts), as exactly as the player knows. */
  position(): number
  /** Seconds in the whole title (0 until it is known). */
  duration(): number
  paused(): boolean
  /** The player has not shown its first frame yet (the first load of this player). Not a stall. */
  loading(): boolean
  /** The video waits for data after its first frame (a seek that restarts a transcode, a slow source). */
  buffering(): boolean
  /** The title has played to its end here. */
  ended(): boolean
  /** The player is stopped by something of its own (an error, a kid's time is up, a tap is awaited): leave it be. */
  blocked(): boolean
  play(): void
  pause(): void
  /** A seek that is not the viewer's: the engine must not hear of it as a change. */
  seek(to: number): void
  /** The speed the element has now (a new source puts it back to 1). */
  rate(): number
  setRate(rate: number): void
  /** The film's gain from ducking (1 = as the viewer set it). */
  setGain(gain: number): void
  /** Another title is on (the next episode): go to it. */
  goToItem(itemId: number): void
}

/** What the viewer did in the player. */
export type Announce = { go: true } | { go: false; reason: string }

/** How many times a move to another title is put again after the server found the place stale. */
const ANNOUNCE_TRIES = 3

export type Transport = { kind: 'play' } | { kind: 'pause' } | { kind: 'seek'; to: number }

export interface TogetherApi {
  putState(id: number, s: TogetherState): Promise<{ state: TogetherState; stale: boolean }>
  getSession(id: number): Promise<TogetherSession>
  clock(): Promise<{ serverMs: number }>
  /** A fresh voice token after the room was lost. */
  join(id: number): Promise<TogetherJoin>
  /** The voice's diagnostics (POST …/diag): one report every few seconds while in the room; absent: none go. */
  diag?(id: number, d: VoiceDiag): Promise<void>
}

/** Joins the voice room; the microphone is not asked for (RoomHandle.setMic does that). */
export type RoomConnector = (url: string, token: string, h: RoomHandlers) => Promise<RoomHandle>

export interface Caption {
  key: number
  kind: 'pause' | 'play' | 'seek' | 'next'
  name: string
  /** The profile that did it (its face is drawn beside the words). */
  by: number
}

export interface FloatingReaction {
  key: number
  emoji: Reaction
  name: string
}

/** What the screen shows of the session. A new object whenever anything in it changes. */
export interface TogetherView {
  /** connecting: the room is being joined; reconnecting, lost: the room is not there (the film plays on, in step by the server's place, asked for every few seconds, and the room is joined again). */
  link: 'connecting' | 'connected' | 'reconnecting' | 'lost'
  members: TogetherMember[]
  /** Profile ids of those speaking now (this profile's too). */
  speaking: number[]
  micOn: boolean
  /** The last try to turn the microphone on was refused; micHint counts the refusals (each one shows the hint again). */
  micDenied: boolean
  micHint: number
  /** The names the film waits for (buffering, or not come yet) and their profile ids, and whether «Начать без него» may be offered. */
  waiting: { names: string[]; ids: number[]; canStartWithout: boolean } | null
  caption: Caption | null
  reactions: FloatingReaction[]
  /** The server closed the session. */
  ended: boolean
}

export interface EngineOptions {
  join: TogetherJoin
  me: { id: number; name: string }
  port: PlayerPort
  connect: RoomConnector
  api: TogetherApi
  /** Wall clock, ms (a test's own). */
  now?: () => number
  /** When (wall clock, ms) the join's answer came in; its `serverMs` was the server's clock then. Default: now. */
  joinedAt?: number
  /** The viewer's film/voices balance (balance.ts) at the start; default BALANCE_DEFAULT. */
  balance?: number
}

/** A corrective seek is made at most this often (ms). */
export const SEEK_COOLDOWN_MS = 3_000
/** A play() that did not take is tried again after this (ms). */
const PLAY_RETRY_MS = 1_500
/** What an action's caption stays on screen (ms). */
export const CAPTION_MS = 2_000
/** The loop's period (ms). */
const TICK_MS = 100
/** How long a voice counts as speaking after its last loud reading (ms): the capsule's glow does not flicker. */
const SPEAK_HOLD_MS = 300
/** Clock pings at the start, and between them (ms). */
const CLOCK_PINGS = 5
const CLOCK_GAP_MS = 150
/** The room is joined again after it was lost, for as long as the session lives: the waits between tries (ms), the last one repeating. */
const REJOIN_WAITS_MS = [2_000, 5_000, 10_000, 20_000, 30_000]
/** While the room is not there (or a put waits to be made again) the server's place is asked for this often (ms). */
const SNAPSHOT_POLL_MS = 5_000
/** The player holds a seek to this much (seconds) before the title's end; the engine's expected place is held to the same. */
const END_HOLD_SEC = 0.5
/** An element's play or pause event this soon after the engine's own call is the engine's (ms). */
const OWN_EVENT_MS = 1_000

export class TogetherEngine {
  view: TogetherView

  private readonly sessionId: number
  private readonly me: { id: number; name: string }
  private readonly connect: RoomConnector
  private readonly api: TogetherApi
  private readonly now: () => number
  private port: PlayerPort
  private room: RoomHandle | undefined
  private roomOn = false
  private rejoining = false
  /** The microphone is to be on (the default; the viewer's own choice after that). */
  private micWanted = true
  private lastSyncAt = -Infinity

  /** The place followed: the server's or a peer's, or this device's own that is on its way to the server. */
  private shared: TogetherState
  /** The highest seq the server or a peer is known to hold (this device's own puts count once the server took them). */
  private seq: number
  /** The highest seq this device has put on its way (so that actions made in a row take one seq each). */
  private outSeq: number
  /** This device's last action that the server could not be told of (unreachable): put again after the next sync. */
  private pending: TogetherState | null = null
  /** The server's clock minus this device's (ms). */
  private offset: number
  private members: TogetherMember[]
  private readonly host: number

  /** Profiles that buffer now (by id), and those the viewer chose to start without. */
  private readonly waiters = new Map<number, { name: string; identity: string }>()
  /** The room identities listed in the room now. */
  private inRoom = new Set<string>()
  private readonly ignored = new Set<number>()
  /** What each profile last said of itself (`wait`): false is «I have a picture». */
  private readonly lastWait = new Map<number, boolean>()
  /** Room identity → profile id (learned from the messages that carry `by`) and → the name in the token. */
  private readonly ids = new Map<string, number>()
  private readonly names = new Map<string, string>()
  private holdSince = 0
  /** The video was paused for a hold (so it plays again when the hold ends). */
  private heldPause = false
  /** The film has been started in this session (a playing state was shared): from then on nobody is waited for to «come». */
  private played: boolean
  /** The ones asked have not all come yet (the film waits for them, once). */
  private wasGathering = false
  /** This player's first frame was shown. */
  private arrived = false
  /** The session was not started when this device came in: the film is waited for to start (and says if it is ready). */
  private readonly opening: boolean
  private reported: 'none' | 'loading' | 'ready' = 'none'

  private bufferingSince = 0
  /** Others were told this device buffers (so the place is put and «ready» said when it ends). */
  private sentWait = false
  /** «Ready» is owed to the others (the room was not there to take it). */
  private owedReady = false
  /** The element's own play/pause events that the engine caused (until when, ms). */
  private readonly expect = { play: 0, pause: 0 }
  private rateActive = false
  private lastSeekAt = -Infinity
  private lastPlayTryAt = -Infinity

  private readonly ducker: Ducker
  private balance: number
  private readonly speakUntil = new Map<number, number>()
  private nextKey = 1
  private captionUntil = 0
  private readonly reactionUntil = new Map<number, number>()

  private timer: ReturnType<typeof setInterval> | undefined
  private listeners = new Set<() => void>()
  private stopped = false

  constructor(o: EngineOptions) {
    this.sessionId = o.join.session.id
    this.me = o.me
    this.port = o.port
    this.connect = o.connect
    this.api = o.api
    this.now = o.now ?? Date.now
    this.shared = o.join.session.state
    this.seq = o.join.session.state.seq
    this.outSeq = this.seq
    this.host = o.join.session.host.id
    // a session whose place was put more than once (the opening one is the host's, paused) is under way
    this.played = o.join.session.state.playing || o.join.session.state.seq > 1
    this.opening = !this.played
    // the join's own clock reading until the pings give a better one
    this.offset = o.join.session.serverMs - (o.joinedAt ?? this.now())
    this.members = o.join.session.members
    this.balance = o.balance ?? BALANCE_DEFAULT
    this.ducker = new Ducker((g) => this.port.setGain(g), DUCK_REMOTE_SUSTAIN_MS)
    this.ducker.setBalance(this.balance)
    this.view = this.makeView({ link: 'connecting', micOn: false, micDenied: false, micHint: 0 })
  }

  // ---------- what the screen listens to ----------

  subscribe(fn: () => void): () => void {
    this.listeners.add(fn)
    return () => this.listeners.delete(fn)
  }

  /** The viewer moved the balance slider: the voices' gain and the film's ducking take it now, no reconnect. */
  setBalance(b: number) {
    this.balance = b
    this.ducker.setBalance(b, this.now())
    this.room?.setBalance(b)
  }

  setPort(port: PlayerPort) {
    this.port = port
  }

  /** Joins the room, learns the server's clock and place, and starts the loop. */
  async start(rtc: { url: string; token: string }): Promise<void> {
    this.timer = setInterval(() => this.tick(), TICK_MS)
    if (!this.port.loading()) this.arrived = true
    void this.measureClock()
    // the server's own place and roster: the join's answer is older by now (a newcomer is never ahead of the room)
    void this.resync()
    // the host's place, paused, so those who come in now arrive where the host is (and wait for the others)
    if (this.shared.seq === 0 && this.shared.by === this.me.id) this.publish({ position: this.port.position(), playing: false })
    if (!(await this.joinRoom(rtc)) && !this.stopped) void this.rejoin()
  }

  /** Ends the session on this device: the room, the loop, the film's gain and speed. */
  stop() {
    if (this.stopped) return
    this.stopped = true
    clearInterval(this.timer)
    this.timer = undefined
    this.room?.disconnect()
    this.room = undefined
    this.port.setGain(1)
    if (this.rateActive) this.port.setRate(1)
    this.listeners.clear()
  }

  // ---------- the room ----------

  private handlers(): RoomHandlers {
    return {
      onMessage: (m, from) => this.onMessage(m, from),
      onLevels: (self, others) => this.onLevels(self, others),
      onParticipants: (list) => this.onParticipants(list),
      onLink: (s) => this.onLink(s),
      balance: this.balance,
      onDiag: this.api.diag ? (d) => void this.api.diag?.(this.sessionId, d).catch(() => undefined) : undefined,
    }
  }

  /** Sends a message to the room; false when the room is not there to take it. */
  private send(m: TogetherMessage): boolean {
    return this.room?.send(m) ?? false
  }

  /** Joins the room (the data channel first, the microphone after); false when it could not. */
  private async joinRoom(rtc: { url: string; token: string }): Promise<boolean> {
    try {
      const room = await this.connect(rtc.url, rtc.token, this.handlers())
      if (this.stopped) {
        room.disconnect()
        return false
      }
      this.room = room
      this.roomOn = true
      this.patch({ link: 'connected' })
      // whoever has the place newer than the snapshot says so
      this.send({ t: 'hello' })
      this.reportArrival()
      // the browser's prompt may stay open for as long as it likes: the room works meanwhile
      if (this.micWanted) void this.turnMicOn(room)
      return true
    } catch {
      if (!this.stopped) this.patch({ link: 'lost' })
      return false
    }
  }

  private async turnMicOn(room: RoomHandle) {
    const ok = await room.setMic(true)
    if (this.stopped || this.room !== room) return
    this.patch(ok ? { micOn: true, micDenied: false } : { micOn: false, micDenied: true, micHint: this.view.micHint + 1 })
  }

  private onLink(s: 'connected' | 'reconnecting' | 'disconnected') {
    if (this.stopped) return
    if (s === 'reconnecting') this.patch({ link: 'reconnecting' })
    else if (s === 'connected') {
      this.patch({ link: 'connected' })
      // the network blinked: what was said meanwhile is lost, the server's snapshot is not
      void this.resync()
      this.send({ t: 'hello' })
    } else if (this.roomOn) {
      this.roomOn = false
      this.patch({ link: 'lost' })
      void this.rejoin()
    }
  }

  /** Joins the room again, with a growing wait between tries, for as long as the session lives. */
  private async rejoin() {
    if (this.rejoining) return
    this.rejoining = true
    try {
      for (let attempt = 0; !this.stopped && !this.roomOn; attempt++) {
        await new Promise((r) => setTimeout(r, REJOIN_WAITS_MS[Math.min(attempt, REJOIN_WAITS_MS.length - 1)]))
        if (this.stopped || this.roomOn) return
        try {
          const j = await this.api.join(this.sessionId)
          if (this.stopped) return
          this.room?.disconnect()
          this.room = undefined
          if (await this.joinRoom(j.rtc)) {
            void this.resync()
            return
          }
        } catch (e) {
          // the session is over, or this profile is no longer in it: nothing to join
          if (e instanceof ApiError && (e.status === 403 || e.status === 404 || e.status === 410)) return
        }
      }
    } finally {
      this.rejoining = false
    }
  }

  // ---------- the server's clock ----------

  private async measureClock() {
    const samples = []
    for (let i = 0; i < CLOCK_PINGS && !this.stopped; i++) {
      const sentMs = this.now()
      try {
        const { serverMs } = await this.api.clock()
        samples.push({ sentMs, serverMs, recvMs: this.now() })
      } catch {
        /* the next one */
      }
      if (i < CLOCK_PINGS - 1) await new Promise((r) => setTimeout(r, CLOCK_GAP_MS))
    }
    if (samples.length > 0 && !this.stopped) this.offset = estimateOffset(samples)
  }

  private serverNow() {
    return this.now() + this.offset
  }

  // ---------- the shared place ----------

  /** The session's place again from the server (after a blink of the network), and who is in it. */
  async resync(): Promise<void> {
    try {
      const s = await this.api.getSession(this.sessionId)
      if (this.stopped) return
      this.members = s.members
      const st = s.state
      const intent = this.pending
      if (intent) {
        // an action made while the server could not be reached: put again, unless somebody acted later than it
        // (by the clock of the actions, not by seq: a later place of a peer may be held already, from the room)
        this.pending = null
        if (st.atMs > intent.atMs) this.adopt(st, true)
        else {
          if (st.seq > this.seq) this.seq = st.seq
          this.publish({ position: expectedPosition(intent, this.serverNow()), playing: intent.playing, itemId: intent.itemId })
        }
      } else this.adopt(st, true)
      this.patch({})
    } catch {
      /* the next poll or event tries again */
    }
  }

  /** The roster changed (together.changed). */
  refresh(s: TogetherSession) {
    this.members = s.members
    this.adopt(s.state, true)
    this.patch({})
  }

  /** The server closed the session (together.ended). */
  end() {
    this.patch({ ended: true })
    this.stop()
  }

  /**
   * A state from elsewhere (the channel, the server): taken when its seq is above the one held. At the same seq it is
   * taken only when it is the server's own (`fromServer`: a snapshot, or a state the room passed on as the server's):
   * two clients that put the same seq at once are decided by the server, in the same way for everyone. A state that
   * the server has not seen (this device's own, on its way) is not replaced by an older one.
   */
  private adopt(s: TogetherState, fromServer = false) {
    const newer = s.seq > this.seq
    const tie = fromServer && s.seq === this.seq && s.seq >= this.shared.seq && !sameState(s, this.shared)
    if (!newer && !tie) return
    // an action of this device still waiting to be put again is overtaken by a later one of somebody else's
    if (this.pending && s.atMs > this.pending.atMs) this.pending = null
    const prev = this.shared
    this.seq = Math.max(this.seq, s.seq)
    this.outSeq = Math.max(this.outSeq, this.seq)
    this.shared = s
    if (s.playing) this.played = true
    if (s.by !== this.me.id) this.say(prev, s)
    if (s.itemId > 0 && s.itemId !== this.port.itemId) {
      this.port.goToItem(s.itemId)
      return
    }
    this.lastSeekAt = -Infinity
    this.syncLocal()
  }

  /** The state this device would put next: a seq above every one seen or put, not yet held. */
  private stateFor(p: { position: number; playing: boolean; itemId?: number }): TogetherState {
    return {
      itemId: p.itemId ?? (this.shared.itemId || this.port.itemId),
      position: Math.max(0, p.position),
      rate: 1,
      playing: p.playing,
      atMs: Math.round(this.serverNow()),
      by: this.me.id,
      seq: Math.max(this.seq, this.outSeq) + 1,
    }
  }

  /** Takes a state of this device as the one followed and tells the room (the server's word is still to come). */
  private hold(s: TogetherState) {
    this.outSeq = Math.max(this.outSeq, s.seq)
    this.shared = s
    if (s.playing) this.played = true
    this.send({ t: 'state', s })
  }

  /** The server took this device's state: it is the server's now, whatever of the same seq was taken from the room meanwhile. */
  private acked(s: TogetherState) {
    this.seq = Math.max(this.seq, s.seq)
    this.pending = null
    if (this.shared.seq <= s.seq && !sameState(this.shared, s)) {
      this.shared = s
      this.lastSeekAt = -Infinity
      this.syncLocal()
    }
  }

  /** The server turned this device's state down (a stale seq): its own state is the truth, and the room is told so. */
  private overruled(theirs: TogetherState) {
    this.pending = null
    this.adopt(theirs, true)
    this.send({ t: 'state', s: theirs, server: true })
  }

  /** The server could not be reached (or failed): the action is kept to be put again, and uses up no seq meanwhile. */
  private unreached(s: TogetherState, e: unknown) {
    // a refusal (not in the session, not allowed) does not get better by trying again
    if (e instanceof ApiError && e.status !== 0 && e.status < 500) return
    this.pending = s
    this.outSeq = this.seq
    this.lastSyncAt = this.now()
  }

  /** Puts a new place (this device's action): held at once, told on the channel and to the server. */
  private publish(p: { position: number; playing: boolean; itemId?: number }) {
    const s = this.stateFor(p)
    this.hold(s)
    this.api.putState(this.sessionId, s).then(
      (r) => {
        if (this.stopped) return
        if (r.stale) this.overruled(r.state)
        else this.acked(s)
      },
      (e) => {
        if (!this.stopped) this.unreached(s, e)
      },
    )
  }

  /** The viewer pressed play or pause (the element's own event) or moved the position. */
  transport(e: Transport) {
    if (this.stopped) return
    if (e.kind === 'seek') this.publish({ position: e.to, playing: this.shared.playing })
    else {
      // the engine's own pause and play are not the viewer's, and nor is a player stopped by something of its own
      if (this.port.blocked() || this.ownEvent(e.kind)) return
      this.publish({ position: this.port.position(), playing: e.kind === 'play' })
    }
    // a seek in flight is not a drift to correct
    this.lastSeekAt = this.now()
  }

  private ownEvent(kind: 'play' | 'pause'): boolean {
    if (this.expect[kind] <= this.now()) return false
    this.expect[kind] = 0
    return true
  }

  /** The engine pauses the video (its element's pause event is not the viewer's). */
  private pauseVideo() {
    if (!this.port.paused()) this.expect.pause = this.now() + OWN_EVENT_MS
    this.port.pause()
  }

  private playVideo() {
    if (this.port.paused()) this.expect.play = this.now() + OWN_EVENT_MS
    this.port.play()
  }

  /**
   * The viewer's player goes on to another title (the next episode): everyone does, when the server allows it (a
   * profile in the session may not watch it, or it is no neighbour of the one playing: 403 and why). The server is
   * asked first, so nobody is sent where the session cannot go; only a refusal holds this player back, and then the
   * room stops where it is, at the end of this title, for everyone.
   */
  async announceItem(itemId: number): Promise<Announce> {
    if (this.stopped || this.shared.itemId === itemId) return { go: true }
    for (let attempt = 0; attempt < ANNOUNCE_TRIES; attempt++) {
      const s = this.stateFor({ position: 0, playing: true, itemId })
      this.outSeq = Math.max(this.outSeq, s.seq)
      try {
        const r = await this.api.putState(this.sessionId, s)
        if (this.stopped) return { go: true }
        if (!r.stale) {
          this.hold(s)
          this.acked(s)
          return { go: true }
        }
        // somebody put a place at the same moment: theirs is the truth; if it already goes there, so does this
        this.overruled(r.state)
        if (r.state.itemId === itemId) return { go: true }
      } catch (e) {
        if (e instanceof ApiError && e.status === 403) {
          this.outSeq = this.seq
          // the title is over here and the room's place still runs: it stops, so nobody plays or seeks over the end
          if (!this.stopped && this.shared.playing) this.publish({ position: this.port.position(), playing: false })
          return { go: false, reason: e.message }
        }
        // the server is out of reach: the room still carries it, and the server is told when it is back
        if (!this.stopped) {
          this.hold(s)
          this.unreached(s, e)
        }
        return { go: true }
      }
    }
    return { go: true }
  }

  // ---------- messages ----------

  private onMessage(m: TogetherMessage, from: { identity: string; name: string }) {
    if (this.stopped) return
    // the room may not list a sender that has only just joined yet: no identity, and the profile is in `by`
    if (from.identity) this.names.set(from.identity, from.name)
    switch (m.t) {
      case 'state':
        this.adopt(m.s, m.server === true)
        break
      case 'react':
        if (m.by !== this.me.id) {
          if (from.identity) this.ids.set(from.identity, m.by)
          this.showReaction(m.e, this.nameOf(m.by) || from.name)
        }
        break
      case 'wait':
        if (m.by === this.me.id) break
        if (from.identity) this.ids.set(from.identity, m.by)
        this.lastWait.set(m.by, m.waiting)
        if (m.waiting) this.waiters.set(m.by, { name: this.nameOf(m.by) || from.name, identity: from.identity })
        else {
          this.waiters.delete(m.by)
          this.ignored.delete(m.by)
        }
        this.syncLocal()
        this.settle(this.now())
        break
      case 'hello':
        this.greet()
        break
    }
  }

  private nameOf(id: number) {
    return this.members.find((x) => x.id === id)?.name ?? ''
  }

  /** The profile behind a room identity: learned from its messages, else by its name when only one profile has it. */
  private idOf(identity: string): number | undefined {
    const known = this.ids.get(identity)
    if (known !== undefined) return known
    const name = this.names.get(identity)
    if (name === undefined) return undefined
    const same = this.members.filter((m) => m.name === name)
    return same.length === 1 ? same[0]!.id : undefined
  }

  private onParticipants(list: { identity: string; name: string }[]) {
    const fresh = list.filter((p) => !this.inRoom.has(p.identity))
    this.inRoom = new Set(list.map((p) => p.identity))
    for (const p of list) this.names.set(p.identity, p.name)
    for (const [id, w] of this.waiters) {
      if (w.identity === '') {
        // its wait came before the room listed it: found by its name when only one in the room has it
        const same = list.filter((p) => p.name === w.name)
        if (same.length === 1) w.identity = same[0]!.identity
      } else if (!this.inRoom.has(w.identity)) {
        // somebody who left the room is not waited for
        this.waiters.delete(id)
        this.ignored.delete(id)
      }
    }
    // a device that has just joined may have lost the greeting it asked for: it is told without asking
    if (fresh.length > 0) this.greet()
    this.syncLocal()
    this.settle(this.now())
  }

  /** What a device that has just come in needs: the place held, and whether this device is ready (a film not started is waited for). */
  private greet() {
    if (this.shared.seq > 0) this.send({ t: 'state', s: this.shared })
    if (this.opening && this.reported !== 'none') this.send({ t: 'wait', by: this.me.id, waiting: !this.arrived })
  }

  // ---------- following the place ----------

  /** The names the film is held for now. */
  private holders(): { id: number; name: string }[] {
    const out: { id: number; name: string }[] = []
    for (const [id, w] of this.waiters) if (!this.ignored.has(id)) out.push({ id, name: w.name })
    // the film has not been started: it waits for those asked who have not come
    if (!this.played) {
      for (const m of this.members) {
        if (m.id === this.me.id || this.ignored.has(m.id) || out.some((h) => h.id === m.id)) continue
        if (m.status === 'invited') out.push({ id: m.id, name: m.name })
        // the host starts it only for those who have shown a picture: joined on the server is not yet there
        else if (m.status === 'joined' && this.host === this.me.id && this.lastWait.get(m.id) !== false) out.push({ id: m.id, name: m.name })
      }
    }
    return out
  }

  private tryPlay(now: number) {
    if (now - this.lastPlayTryAt < PLAY_RETRY_MS) return
    this.lastPlayTryAt = now
    this.playVideo()
  }

  /** Makes the local video what the shared place says: held, paused, playing in step. */
  private syncLocal() {
    if (this.stopped || this.port.blocked()) return
    const now = this.now()
    const s = this.shared
    if (this.holders().length > 0) {
      if (!this.port.paused()) {
        this.pauseVideo()
        this.heldPause = true
      }
      return
    }
    // the room's place runs on past the title's end: held to the title's length
    const dur = this.port.duration()
    let expected = expectedPosition(s, this.serverNow())
    if (dur > 0) expected = Math.min(expected, Math.max(0, dur - END_HOLD_SEC))
    if (this.port.ended()) {
      // at the end of the title it stays there (playing it would start it over): unless the room has gone back
      if (dur <= 0 || expected > dur - SYNC_SEEK_DRIFT_SEC) return
      this.lastSeekAt = now
      this.port.seek(expected)
      if (s.playing) this.tryPlay(now)
      return
    }
    if (this.heldPause) {
      this.heldPause = false
      if (s.playing && this.port.paused()) this.tryPlay(now)
    }
    // a paused room is not played for, not even by a video that has no picture yet
    if (!s.playing && !this.port.paused()) this.pauseVideo()
    // the first frame, or data, is still on its way: nothing to follow yet
    if (this.port.loading() || this.port.buffering()) return
    const local = this.port.position()
    if (!s.playing) {
      if (this.rateActive) this.setRate(1)
      if (Math.abs(local - expected) >= SYNC_IGNORE_DRIFT_SEC && now - this.lastSeekAt >= SEEK_COOLDOWN_MS) {
        this.lastSeekAt = now
        this.port.seek(expected)
      }
      return
    }
    if (this.port.paused()) {
      this.tryPlay(now)
      return
    }
    const c = correction(local, expected, this.rateActive)
    if (c.kind === 'none') {
      if (this.rateActive) this.setRate(1)
    } else if (c.kind === 'rate') {
      this.setRate(c.rate)
    } else if (now - this.lastSeekAt >= SEEK_COOLDOWN_MS) {
      this.lastSeekAt = now
      if (this.rateActive) this.setRate(1)
      this.port.seek(c.to)
    }
  }

  private setRate(rate: number) {
    this.rateActive = rate !== 1
    // the element is asked, not remembered: a new source (a part, a restarted transcode) puts its speed back to 1
    if (this.port.rate() === rate) return
    this.port.setRate(rate)
  }

  /** «Начать без них»: the film goes on without those it waits for. */
  startWithout() {
    if (this.stopped) return
    for (const h of this.holders()) this.ignored.add(h.id)
    // a new place of this device's own: nobody is to seek over the time the wait took
    this.publish({ position: this.port.position(), playing: true })
    this.syncLocal()
    this.patch({})
  }

  // ---------- the loop ----------

  private tick() {
    if (this.stopped) return
    const now = this.now()
    this.ducker.tick(now)
    if (!this.arrived && !this.port.loading()) this.arrived = true
    this.watchBuffering(now)
    this.reportArrival()
    this.startWhenAllCame()
    this.keepInStep(now)
    this.syncLocal()
    this.settle(now)
  }

  /** Without the room, or with an action the server has not taken, the server's place is asked for every few seconds. */
  private keepInStep(now: number) {
    const out = this.view.link === 'reconnecting' || this.view.link === 'lost'
    if (!out && !this.pending) return
    if (now - this.lastSyncAt < SNAPSHOT_POLL_MS) return
    this.lastSyncAt = now
    void this.resync()
  }

  /**
   * The host starts the film once everyone asked has come and shown a picture (theirs is the `wait` that ends): the
   * opening place it put was paused. It starts from where its own player is, with a picture of its own.
   */
  private startWhenAllCame() {
    if (this.played || this.shared.by !== this.me.id || this.host !== this.me.id) return
    if (this.holders().length > 0) {
      this.wasGathering = true
      return
    }
    if (this.wasGathering && this.arrived) {
      this.wasGathering = false
      this.publish({ position: this.port.position(), playing: true })
    }
  }

  /**
   * A film not started yet is waited for: once in the room a device says it is loading (`wait`) or, if it has its
   * first frame already, that it is ready (`wait` ended), so the host does not start it before this device has a
   * picture. A film under way is not: coming in late is followed (the picture, then the room's place), not announced.
   */
  private reportArrival() {
    if (!this.opening || !this.roomOn || this.stopped) return
    const now = this.arrived ? 'ready' : 'loading'
    if (this.reported === now) return
    if (this.send({ t: 'wait', by: this.me.id, waiting: !this.arrived })) this.reported = now
  }

  /**
   * This device's own buffering, after its first frame: told to the others after a second (when the room can take
   * it); when it ends, the place is put again. The first load is not buffering, and a wait that went nowhere is not
   * counted as told.
   */
  private watchBuffering(now: number) {
    if (!this.arrived) return
    if (this.port.buffering()) {
      if (this.bufferingSince === 0) this.bufferingSince = now
      else if (!this.sentWait && now - this.bufferingSince >= SYNC_BUFFER_WAIT_SEC * 1000) {
        if (this.send({ t: 'wait', by: this.me.id, waiting: true })) this.sentWait = true
      }
    } else if (this.bufferingSince !== 0) {
      this.bufferingSince = 0
      if (this.sentWait) {
        this.sentWait = false
        // the place first, then «ready»: the others take the new place while still held, and go on from it
        this.publish({ position: this.port.position(), playing: this.shared.playing })
        this.owedReady = true
      }
    }
    if (this.owedReady && this.send({ t: 'wait', by: this.me.id, waiting: false })) this.owedReady = false
  }

  /** Time-driven parts of the view: the wait's button, the speakers' glow, the caption and reactions. */
  private settle(now: number) {
    const holders = this.holders()
    if (holders.length > 0 && this.holdSince === 0) this.holdSince = now
    if (holders.length === 0) this.holdSince = 0
    const reactions = this.view.reactions.filter((r) => (this.reactionUntil.get(r.key) ?? 0) > now)
    for (const k of [...this.reactionUntil.keys()]) if (!reactions.some((r) => r.key === k)) this.reactionUntil.delete(k)
    const caption = this.view.caption && now < this.captionUntil ? this.view.caption : null
    const speaking = this.speakingIds(now)
    const waiting = this.waitingView(now, holders)
    const v = this.view
    if (
      reactions.length !== v.reactions.length ||
      caption !== v.caption ||
      speaking.join('\n') !== v.speaking.join('\n') ||
      waiting?.canStartWithout !== v.waiting?.canStartWithout ||
      waiting?.names.join('\n') !== v.waiting?.names.join('\n') ||
      waiting?.ids.join('\n') !== v.waiting?.ids.join('\n')
    ) {
      this.patch({ reactions, caption, speaking, waiting })
    }
  }

  private waitingView(now: number, holders: { id: number; name: string }[]): TogetherView['waiting'] {
    if (holders.length === 0) return null
    return { names: holders.map((h) => h.name), ids: holders.map((h) => h.id), canStartWithout: this.holdSince !== 0 && now - this.holdSince >= SYNC_START_WITHOUT_MS }
  }

  // ---------- voices ----------

  /** `others` are the levels of the voices in the room by room identity. */
  private onLevels(self: number, others: Record<string, number>) {
    if (this.stopped) return
    const now = this.now()
    let loudest = 0
    for (const [identity, level] of Object.entries(others)) {
      loudest = Math.max(loudest, level)
      if (level < DUCK_LEVEL_THRESHOLD) continue
      const id = this.idOf(identity)
      if (id !== undefined) this.speakUntil.set(id, now + SPEAK_HOLD_MS)
    }
    if (self >= DUCK_LEVEL_THRESHOLD && this.view.micOn) this.speakUntil.set(this.me.id, now + SPEAK_HOLD_MS)
    this.ducker.remoteLevel(loudest, now)
    this.ducker.selfLevel(this.view.micOn ? self : 0, now)
    this.settle(now)
  }

  private speakingIds(now: number): number[] {
    const out: number[] = []
    for (const [id, until] of this.speakUntil) {
      if (until > now) out.push(id)
      else this.speakUntil.delete(id)
    }
    return out.sort((a, b) => a - b)
  }

  /** Turns the microphone on or off; a refusal is told (micDenied) and the film goes on. */
  async toggleMic(): Promise<void> {
    if (this.stopped) return
    const room = this.room
    if (!room || !this.roomOn) return
    if (this.view.micOn) {
      this.micWanted = false
      await room.setMic(false)
      this.patch({ micOn: false })
      return
    }
    this.micWanted = true
    const ok = await room.setMic(true)
    if (this.stopped) return
    this.patch(ok ? { micOn: true, micDenied: false } : { micOn: false, micDenied: true, micHint: this.view.micHint + 1 })
  }

  // ---------- reactions and captions ----------

  react(e: Reaction) {
    if (this.stopped) return
    this.send({ t: 'react', e, by: this.me.id })
    this.showReaction(e, this.me.name)
  }

  private showReaction(emoji: Reaction, name: string) {
    const key = this.nextKey++
    this.reactionUntil.set(key, this.now() + REACTION_MS)
    this.patch({ reactions: [...this.view.reactions, { key, emoji, name }] })
  }

  /** Says what another profile did: a pause, a start, a seek, another title. */
  private say(prev: TogetherState, s: TogetherState) {
    const name = this.nameOf(s.by)
    if (!name) return
    let kind: Caption['kind'] | null = null
    if (s.itemId > 0 && prev.itemId > 0 && s.itemId !== prev.itemId) kind = 'next'
    else if (s.playing !== prev.playing) kind = s.playing ? 'play' : 'pause'
    else if (Math.abs(expectedPosition(s, s.atMs) - expectedPosition(prev, s.atMs)) > 2) kind = 'seek'
    if (!kind) return
    this.captionUntil = this.now() + CAPTION_MS
    this.patch({ caption: { key: this.nextKey++, kind, name, by: s.by } })
  }

  // ---------- the view ----------

  private makeView(over: Partial<TogetherView> & Pick<TogetherView, 'link' | 'micOn' | 'micDenied' | 'micHint'>): TogetherView {
    return { members: this.members, speaking: [], waiting: null, caption: null, reactions: [], ended: false, ...over }
  }

  private patch(p: Partial<TogetherView>) {
    this.view = { ...this.view, members: this.members, ...p }
    for (const fn of this.listeners) fn()
  }
}

/** The same place: every field of the two states agrees. */
function sameState(a: TogetherState, b: TogetherState): boolean {
  return a.itemId === b.itemId && a.position === b.position && a.rate === b.rate && a.playing === b.playing && a.atMs === b.atMs && a.by === b.by && a.seq === b.seq
}
