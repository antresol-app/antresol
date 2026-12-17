// One watched-together session on this device: it keeps the shared place (the server's snapshot, then the data
// channel's messages), makes the local video follow it by the rules of sync.ts, pauses it for somebody who buffers,
// ducks it for somebody who speaks, and says what the capsule and the captions show. It knows the player only
// through PlayerPort and the voice room only through RoomHandle, so the rules run without either.
//
// The rules a loop needs to be kept out of (docs: Review Focus of the plan):
// - a position is the whole title's (parts and a restarted transcode session included), from the player;
// - a client that buffers for over a second says so (`wait`), everyone holds, and when it is ready again it puts a
//   new place (its own, playing) before it says it is done, so nobody has to seek over the time the wait took;
// - a corrective seek is made at most every SEEK_COOLDOWN_MS, and never while the video is buffering.
import { ApiError } from '../api/client'
import type { TogetherJoin, TogetherMember, TogetherSession, TogetherState } from '../api/types'
import { estimateOffset } from './clock'
import { DUCK_LEVEL_THRESHOLD, Ducker } from './ducking'
import { REACTION_MS, type Reaction, type TogetherMessage } from './protocol'
import { SYNC_BUFFER_WAIT_SEC, SYNC_IGNORE_DRIFT_SEC, SYNC_START_WITHOUT_MS, correction, expectedPosition } from './sync'
import type { RoomHandle, RoomHandlers } from './roomClient'

/** What the engine does to the local video; VideoPlayer supplies it. */
export interface PlayerPort {
  /** The title now playing (library item id). */
  itemId: number
  /** Seconds on the whole title (all parts), as exactly as the player knows. */
  position(): number
  paused(): boolean
  /** The video waits for data. */
  buffering(): boolean
  /** The player is stopped by something of its own (an error, a kid's time is up, a tap is awaited): leave it be. */
  blocked(): boolean
  play(): void
  pause(): void
  /** A seek that is not the viewer's: the engine must not hear of it as a change. */
  seek(to: number): void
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
}

export type RoomConnector = (url: string, token: string, h: RoomHandlers, mic?: boolean) => Promise<RoomHandle & { micOn: boolean }>

export interface Caption {
  key: number
  kind: 'pause' | 'play' | 'seek' | 'next'
  name: string
}

export interface FloatingReaction {
  key: number
  emoji: Reaction
  name: string
}

/** What the screen shows of the session. A new object whenever anything in it changes. */
export interface TogetherView {
  /** connecting: the room is being joined; lost: it could not be kept (the film plays on, in step only by the server's snapshot). */
  link: 'connecting' | 'connected' | 'reconnecting' | 'lost'
  members: TogetherMember[]
  /** Profile names of those speaking now (this profile's too). */
  speaking: string[]
  micOn: boolean
  /** The last try to turn the microphone on was refused; micHint counts the refusals (each one shows the hint again). */
  micDenied: boolean
  micHint: number
  /** The names the film waits for (buffering, or not come yet), and whether «Начать без него» may be offered. */
  waiting: { names: string[]; canStartWithout: boolean } | null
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
/** The room is joined again after it was lost: tries and their waits (ms). */
const REJOIN_WAITS_MS = [2_000, 5_000, 10_000]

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

  private shared: TogetherState
  private seq: number
  /** The server's clock minus this device's (ms). */
  private offset: number
  private members: TogetherMember[]

  /** Profiles that buffer now (by id → name), and those the viewer chose to start without. */
  private readonly waiters = new Map<number, string>()
  private readonly ignored = new Set<number>()
  private holdSince = 0
  /** The video was paused for a hold (so it plays again when the hold ends). */
  private heldPause = false
  /** The film has been started in this session (a playing state was shared): from then on nobody is waited for to «come». */
  private played: boolean
  /** The ones asked have not all come yet (the film waits for them, once). */
  private wasGathering = false

  private bufferingSince = 0
  private sentWait = false
  private rateActive = false
  private lastSeekAt = -Infinity
  private lastPlayTryAt = -Infinity

  private readonly ducker: Ducker
  private readonly speakUntil = new Map<string, number>()
  private nextKey = 1
  private captionUntil = 0
  private readonly reactionUntil = new Map<number, number>()

  private timer: ReturnType<typeof setInterval> | undefined
  private listeners = new Set<() => void>()
  private stopped = false
  /** The speed last given to the player (1 until a nudge). */
  private appliedRate = 1

  constructor(o: EngineOptions) {
    this.sessionId = o.join.session.id
    this.me = o.me
    this.port = o.port
    this.connect = o.connect
    this.api = o.api
    this.now = o.now ?? Date.now
    this.shared = o.join.session.state
    this.seq = o.join.session.state.seq
    // a session whose place was put more than once (the opening one is the host's, paused) is under way
    this.played = o.join.session.state.playing || o.join.session.state.seq > 1
    // the join's own clock reading until the pings give a better one
    this.offset = o.join.session.serverMs - (o.joinedAt ?? this.now())
    this.members = o.join.session.members
    this.ducker = new Ducker((g) => this.port.setGain(g))
    this.view = this.makeView({ link: 'connecting', micOn: false, micDenied: false, micHint: 0 })
  }

  // ---------- what the screen listens to ----------

  subscribe(fn: () => void): () => void {
    this.listeners.add(fn)
    return () => this.listeners.delete(fn)
  }

  setPort(port: PlayerPort) {
    this.port = port
  }

  /** Joins the room, learns the server's clock and starts the loop. */
  async start(rtc: { url: string; token: string }): Promise<void> {
    this.timer = setInterval(() => this.tick(), TICK_MS)
    void this.measureClock()
    // the host's place, paused, so those who come in now arrive where the host is (and wait for the others)
    if (this.shared.seq === 0 && this.shared.by === this.me.id) this.publish({ position: this.port.position(), playing: false })
    await this.joinRoom(rtc)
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
    }
  }

  private async joinRoom(rtc: { url: string; token: string }) {
    try {
      const room = await this.connect(rtc.url, rtc.token, this.handlers(), true)
      if (this.stopped) {
        room.disconnect()
        return
      }
      this.room = room
      this.roomOn = true
      this.patch({ link: 'connected', micOn: room.micOn, ...(room.micOn ? {} : { micDenied: true, micHint: this.view.micHint + 1 }) })
      // whoever has the place newer than the snapshot says so
      room.send({ t: 'hello' })
    } catch {
      if (!this.stopped) this.patch({ link: 'lost' })
    }
  }

  private onLink(s: 'connected' | 'reconnecting' | 'disconnected') {
    if (this.stopped) return
    if (s === 'reconnecting') this.patch({ link: 'reconnecting' })
    else if (s === 'connected') {
      this.patch({ link: 'connected' })
      // the network blinked: what was said meanwhile is lost, the server's snapshot is not
      void this.resync()
      this.room?.send({ t: 'hello' })
    } else if (this.roomOn) {
      this.roomOn = false
      this.patch({ link: 'lost' })
      void this.rejoin(0)
    }
  }

  private async rejoin(attempt: number) {
    const wait = REJOIN_WAITS_MS[attempt]
    if (wait === undefined || this.stopped) return
    await new Promise((r) => setTimeout(r, wait))
    if (this.stopped) return
    try {
      const j = await this.api.join(this.sessionId)
      this.room?.disconnect()
      this.room = undefined
      await this.joinRoom(j.rtc)
      if (this.roomOn) void this.resync()
      else void this.rejoin(attempt + 1)
    } catch {
      void this.rejoin(attempt + 1)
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
      this.adopt(s.state)
      this.patch({})
    } catch {
      /* the next event or tick tries again */
    }
  }

  /** The roster changed (together.changed). */
  refresh(s: TogetherSession) {
    this.members = s.members
    this.adopt(s.state)
    this.patch({})
  }

  /** The server closed the session (together.ended). */
  end() {
    this.patch({ ended: true })
    this.stop()
  }

  /** A state from elsewhere (the channel, the server): taken when it is newer than the one held. */
  private adopt(s: TogetherState) {
    if (s.seq <= this.seq) return
    const prev = this.shared
    this.seq = s.seq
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

  /** The server's answer to a state put that it found stale: its own state is the truth, even at the same seq. */
  private adoptServer(s: TogetherState) {
    if (s.seq < this.seq) return
    this.seq = s.seq
    this.shared = s
    if (s.playing) this.played = true
    this.lastSeekAt = -Infinity
    this.syncLocal()
  }

  /** The state this device would put next (its seq above every one seen), not yet held. */
  private stateFor(p: { position: number; playing: boolean; itemId?: number }): TogetherState {
    return {
      itemId: p.itemId ?? (this.shared.itemId || this.port.itemId),
      position: Math.max(0, p.position),
      rate: 1,
      playing: p.playing,
      atMs: Math.round(this.serverNow()),
      by: this.me.id,
      seq: Math.max(this.seq, this.shared.seq) + 1,
    }
  }

  /** Takes a state of this device as the shared one and tells the room. */
  private hold(s: TogetherState) {
    this.seq = s.seq
    this.shared = s
    if (s.playing) this.played = true
    this.room?.send({ t: 'state', s })
  }

  /** Puts a new place (this device's action): held at once, told on the channel and to the server. */
  private publish(p: { position: number; playing: boolean; itemId?: number }) {
    const s = this.stateFor(p)
    this.hold(s)
    this.api.putState(this.sessionId, s).then(
      (r) => {
        if (r.stale && !this.stopped) this.adoptServer(r.state)
      },
      () => undefined,
    )
  }

  /** The viewer pressed play or pause or moved the position. */
  transport(e: Transport) {
    if (this.stopped) return
    if (e.kind === 'seek') this.publish({ position: e.to, playing: this.shared.playing })
    else this.publish({ position: this.port.position(), playing: e.kind === 'play' })
    // a seek in flight is not a drift to correct
    this.lastSeekAt = this.now()
  }

  /**
   * The viewer's player goes on to another title (the next episode): everyone does, when the server allows it (a
   * profile in the session may not watch it, or it is no neighbour of the one playing: 403 and why). The server is
   * asked first, so nobody is sent where the session cannot go; only a refusal holds this player back.
   */
  async announceItem(itemId: number): Promise<Announce> {
    if (this.stopped || this.shared.itemId === itemId) return { go: true }
    for (let attempt = 0; attempt < ANNOUNCE_TRIES; attempt++) {
      const s = this.stateFor({ position: 0, playing: true, itemId })
      try {
        const r = await this.api.putState(this.sessionId, s)
        if (this.stopped) return { go: true }
        if (!r.stale) {
          this.hold(s)
          return { go: true }
        }
        // somebody put a place at the same moment: theirs is the truth; if it already goes there, so does this
        this.adoptServer(r.state)
        if (r.state.itemId === itemId) return { go: true }
      } catch (e) {
        if (e instanceof ApiError && e.status === 403) return { go: false, reason: e.message }
        // the server is out of reach: the room still carries it
        if (!this.stopped) this.hold(s)
        return { go: true }
      }
    }
    return { go: true }
  }

  // ---------- messages ----------

  private onMessage(m: TogetherMessage, from: { name: string }) {
    if (this.stopped) return
    switch (m.t) {
      case 'state':
        this.adopt(m.s)
        break
      case 'react':
        if (m.by !== this.me.id) this.showReaction(m.e, this.nameOf(m.by) || from.name)
        break
      case 'wait':
        if (m.by === this.me.id) break
        if (m.waiting) this.waiters.set(m.by, this.nameOf(m.by) || from.name)
        else {
          this.waiters.delete(m.by)
          this.ignored.delete(m.by)
        }
        this.syncLocal()
        this.settle(this.now())
        break
      case 'hello':
        if (this.shared.seq > 0) this.room?.send({ t: 'state', s: this.shared })
        break
    }
  }

  private nameOf(id: number) {
    return this.members.find((x) => x.id === id)?.name ?? ''
  }

  private onParticipants(list: { identity: string; name: string }[]) {
    // somebody who left the room is not waited for
    const here = new Set(list.map((p) => p.name))
    for (const [id, name] of this.waiters) {
      if (!here.has(name)) {
        this.waiters.delete(id)
        this.ignored.delete(id)
      }
    }
    this.syncLocal()
    this.settle(this.now())
  }

  // ---------- following the place ----------

  /** The names the film is held for now. */
  private holders(): { id: number; name: string }[] {
    const out: { id: number; name: string }[] = []
    for (const [id, name] of this.waiters) if (!this.ignored.has(id)) out.push({ id, name })
    // the film has not been started: it waits for those asked who have not come
    if (!this.played) {
      for (const m of this.members) if (m.status === 'invited' && m.id !== this.me.id && !this.ignored.has(m.id)) out.push({ id: m.id, name: m.name })
    }
    return out
  }

  private tryPlay(now: number) {
    if (now - this.lastPlayTryAt < PLAY_RETRY_MS) return
    this.lastPlayTryAt = now
    this.port.play()
  }

  /** Makes the local video what the shared place says: held, paused, playing in step. */
  private syncLocal() {
    if (this.stopped || this.port.blocked()) return
    const now = this.now()
    const s = this.shared
    if (this.holders().length > 0) {
      if (!this.port.paused()) {
        this.port.pause()
        this.heldPause = true
      }
      return
    }
    if (this.heldPause) {
      this.heldPause = false
      if (s.playing && this.port.paused()) this.tryPlay(now)
    }
    // data is still on its way: nothing to follow yet
    if (this.port.buffering()) return
    const local = this.port.position()
    const expected = expectedPosition(s, this.serverNow())
    if (!s.playing) {
      if (!this.port.paused()) this.port.pause()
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
    // the same speed is not set again every tick (the element would restart its audio for nothing)
    if (this.appliedRate === rate) return
    this.appliedRate = rate
    this.rateActive = rate !== 1
    this.port.setRate(rate)
  }

  /** «Начать без него»: the film goes on without those it waits for. */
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
    this.watchBuffering(now)
    this.startWhenAllCame()
    this.syncLocal()
    this.settle(now)
  }

  /** Everyone asked has answered: the host (whose opening place it is) starts the film. */
  private startWhenAllCame() {
    const gathering = !this.played && this.members.some((m) => m.status === 'invited' && m.id !== this.me.id && !this.ignored.has(m.id))
    if (this.wasGathering && !gathering && !this.played && this.shared.by === this.me.id) {
      this.publish({ position: this.port.position(), playing: true })
    }
    this.wasGathering = gathering
  }

  /** This device's own buffering: told to the others after a second; when it ends, the place is put again. */
  private watchBuffering(now: number) {
    if (this.port.buffering()) {
      if (this.bufferingSince === 0) this.bufferingSince = now
      else if (!this.sentWait && now - this.bufferingSince >= SYNC_BUFFER_WAIT_SEC * 1000) {
        this.sentWait = true
        this.room?.send({ t: 'wait', by: this.me.id, waiting: true })
      }
    } else if (this.bufferingSince !== 0) {
      this.bufferingSince = 0
      if (this.sentWait) {
        this.sentWait = false
        // the place first, then «ready»: the others take the new place while still held, and go on from it
        this.publish({ position: this.port.position(), playing: this.shared.playing })
        this.room?.send({ t: 'wait', by: this.me.id, waiting: false })
      }
    }
  }

  /** Time-driven parts of the view: the wait's button, the speakers' glow, the caption and reactions. */
  private settle(now: number) {
    const holders = this.holders()
    if (holders.length > 0 && this.holdSince === 0) this.holdSince = now
    if (holders.length === 0) this.holdSince = 0
    const reactions = this.view.reactions.filter((r) => (this.reactionUntil.get(r.key) ?? 0) > now)
    for (const k of [...this.reactionUntil.keys()]) if (!reactions.some((r) => r.key === k)) this.reactionUntil.delete(k)
    const caption = this.view.caption && now < this.captionUntil ? this.view.caption : null
    const speaking = this.speakingNames(now)
    const waiting = this.waitingView(now, holders)
    const v = this.view
    if (
      reactions.length !== v.reactions.length ||
      caption !== v.caption ||
      speaking.join('\n') !== v.speaking.join('\n') ||
      waiting?.canStartWithout !== v.waiting?.canStartWithout ||
      waiting?.names.join('\n') !== v.waiting?.names.join('\n')
    ) {
      this.patch({ reactions, caption, speaking, waiting })
    }
  }

  private waitingView(now: number, holders: { name: string }[]): TogetherView['waiting'] {
    if (holders.length === 0) return null
    return { names: holders.map((h) => h.name), canStartWithout: this.holdSince !== 0 && now - this.holdSince >= SYNC_START_WITHOUT_MS }
  }

  // ---------- voices ----------

  private onLevels(self: number, others: Record<string, number>) {
    if (this.stopped) return
    const now = this.now()
    let loudest = 0
    for (const [name, level] of Object.entries(others)) {
      loudest = Math.max(loudest, level)
      if (level >= DUCK_LEVEL_THRESHOLD) this.speakUntil.set(name, now + SPEAK_HOLD_MS)
    }
    if (self >= DUCK_LEVEL_THRESHOLD && this.view.micOn) this.speakUntil.set(this.me.name, now + SPEAK_HOLD_MS)
    this.ducker.remoteLevel(loudest, now)
    this.ducker.selfLevel(this.view.micOn ? self : 0, now)
    this.settle(now)
  }

  private speakingNames(now: number): string[] {
    const out: string[] = []
    for (const [name, until] of this.speakUntil) {
      if (until > now) out.push(name)
      else this.speakUntil.delete(name)
    }
    return out.sort()
  }

  /** Turns the microphone on or off; a refusal is told (micDenied) and the film goes on. */
  async toggleMic(): Promise<void> {
    if (this.stopped) return
    const room = this.room
    if (!room) return
    if (this.view.micOn) {
      await room.setMic(false)
      this.patch({ micOn: false })
      return
    }
    const ok = await room.setMic(true)
    this.patch(ok ? { micOn: true, micDenied: false } : { micOn: false, micDenied: true, micHint: this.view.micHint + 1 })
  }

  // ---------- reactions and captions ----------

  react(e: Reaction) {
    if (this.stopped) return
    this.room?.send({ t: 'react', e, by: this.me.id })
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
    this.patch({ caption: { key: this.nextKey++, kind, name } })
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
