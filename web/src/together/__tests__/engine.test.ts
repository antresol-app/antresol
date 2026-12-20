// The session's rules on one device, against a fake video and a fake room: following the shared place, holding for
// somebody who buffers, ducking, reactions, and the ways a loop could start (a wait ending in a seek that makes the
// wait again).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { TogetherJoin, TogetherMember, TogetherSession, TogetherState } from '../../api/types'
import { SEEK_COOLDOWN_MS, TogetherEngine, type TogetherApi } from '../engine'
import type { TogetherMessage } from '../protocol'
import type { RoomHandlers } from '../roomClient'
import { ApiError } from '../../api/client'
import { FakeVideo } from './fakes'
import type { VoiceDiag } from '../voiceDiag'

const ME = { id: 1, name: 'Мама' }
const member = (id: number, name: string, status: TogetherMember['status'] = 'joined'): TogetherMember => ({ id, name, avatar: 'grad-1', status })
const state = (over: Partial<TogetherState> = {}): TogetherState => ({ itemId: 7, position: 100, rate: 1, playing: true, atMs: Date.now(), by: 2, seq: 3, ...over })

interface RigOptions {
  session?: Partial<TogetherSession>
  members?: TogetherMember[]
  /** The microphone: allowed (default), refused, or a prompt nobody has answered. */
  mic?: boolean | 'pending'
  /** The player has not shown its first frame yet. */
  loading?: boolean
  /** How the room connects: at once (default), when the test opens it, or not at all until `ctl.room` is set to 'now'. */
  room?: 'now' | 'late' | 'down'
  /** Keep what went out while the rig started (the default drops it). */
  keepSent?: boolean
  /** The viewer's balance at the start (default: the middle). */
  balance?: number
}

interface Rig {
  engine: TogetherEngine
  video: FakeVideo
  sent: TogetherMessage[]
  puts: TogetherState[]
  handlers: RoomHandlers
  setMic: ReturnType<typeof vi.fn>
  /** The room's balance setter. */
  roomBalance: ReturnType<typeof vi.fn>
  put: { next: (s: TogetherState) => Promise<{ state: TogetherState; stale: boolean }> }
  mic: { allowed: boolean | 'pending'; answer: ((ok: boolean) => void) | null }
  /** The room and the server as the test controls them. */
  ctl: { room: 'now' | 'late' | 'down'; open: () => void; sendOk: boolean; session: TogetherSession; gets: number; joins: number; getFails: boolean }
  hear: (m: TogetherMessage, name?: string, identity?: string) => void
  /** The voice's diagnostics that went to the server: the session's id and the report. */
  diags: [number, VoiceDiag][]
}

async function rig(over: RigOptions = {}): Promise<Rig> {
  const video = new FakeVideo()
  video.loading = over.loading ?? false
  const sent: TogetherMessage[] = []
  const puts: TogetherState[] = []
  const put = { next: async (s: TogetherState) => ({ state: s, stale: false }) }
  const mic: Rig['mic'] = { allowed: over.mic ?? true, answer: null }
  let handlers!: RoomHandlers
  const roomBalance = vi.fn()
  const setMic = vi.fn((on: boolean): Promise<boolean> => {
    if (!on) return Promise.resolve(true)
    if (mic.allowed === 'pending') return new Promise<boolean>((res) => (mic.answer = res))
    return Promise.resolve(mic.allowed)
  })
  const session: TogetherSession = {
    id: 5,
    item: { id: 7, title: 'Дюна', poster: '' },
    host: { id: 2, name: 'Саша', avatar: 'grad-2' },
    members: over.members ?? [member(1, 'Мама'), member(2, 'Саша'), member(3, 'Папа')],
    state: state({ seq: 3, playing: true, position: 100, atMs: Date.now() }),
    serverMs: Date.now(),
    ...over.session,
  }
  const join: TogetherJoin = { session, rtc: { url: 'https://x/api/together/rtc', token: 't' } }
  const ctl: Rig['ctl'] = { room: over.room ?? 'now', open: () => undefined, sendOk: true, session, gets: 0, joins: 0, getFails: false }
  const diags: [number, VoiceDiag][] = []
  const api: TogetherApi = {
    diag: async (id, d) => {
      diags.push([id, d])
    },
    putState: async (_id, s) => {
      puts.push(s)
      return put.next(s)
    },
    getSession: async () => {
      ctl.gets++
      if (ctl.getFails) throw new ApiError(0, 'offline')
      return ctl.session
    },
    clock: async () => ({ serverMs: Date.now() }),
    join: async () => {
      ctl.joins++
      return join
    },
  }
  const engine = new TogetherEngine({
    join,
    me: ME,
    port: video.port(),
    api,
    balance: over.balance,
    connect: async (_url, _token, h) => {
      handlers = h
      if (ctl.room === 'down') throw new Error('the voice service is out of reach')
      if (ctl.room === 'late') await new Promise<void>((res) => (ctl.open = res))
      return {
        setMic,
        setBalance: roomBalance,
        disconnect: vi.fn(),
        send: (m) => {
          if (!ctl.sendOk) return false
          sent.push(m)
          return true
        },
      }
    },
  })
  void engine.start(join.rtc)
  // the clock pings (5 of them, 150 ms apart) are in
  await vi.advanceTimersByTimeAsync(800)
  if (!over.keepSent) sent.length = 0
  return { engine, video, sent, puts, handlers, setMic, roomBalance, put, mic, ctl, diags, hear: (m, name = 'Саша', identity = 'u' + name) => handlers.onMessage(m, { identity, name }) }
}

beforeEach(() => {
  vi.useFakeTimers({ now: 1_700_000_000_000 })
})
afterEach(() => {
  vi.useRealTimers()
})

describe('following the shared place', () => {
  it('aStateWithAGreaterSeqSeeksWhenTheDriftIsOverTwoSeconds', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, position: 200, atMs: Date.now() }) })
    expect(r.video.seeks).toEqual([200])
    r.engine.stop()
  })

  it('aStateWithAGreaterSeqNudgesTheSpeedWhenTheDriftIsHalfASecond', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, position: r.video.position() + 0.5, atMs: Date.now() }) })
    expect(r.video.seeks).toEqual([])
    expect(r.video.rate).toBe(1.05)
    // caught up: the speed goes back to 1
    await vi.advanceTimersByTimeAsync(11_000)
    expect(r.video.rate).toBe(1)
    r.engine.stop()
  })

  it('aStateWithASmallerOrEqualSeqIsIgnored', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 3, position: 500 }) })
    r.hear({ t: 'state', s: state({ seq: 2, position: 500 }) })
    expect(r.video.seeks).toEqual([])
    r.engine.stop()
  })

  it('aPausedStatePausesAndMovesToItsPosition', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, playing: false, position: 300 }) })
    expect(r.video.paused).toBe(true)
    expect(r.video.seeks).toEqual([300])
    r.engine.stop()
  })

  it('aPlayingStateStartsAPausedVideo', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, playing: false, position: 100 }) })
    r.hear({ t: 'state', s: state({ seq: 5, playing: true, position: 100, atMs: Date.now() }) })
    expect(r.video.paused).toBe(false)
    r.engine.stop()
  })

  it('theLateComerStartsFromTheSnapshotsExpectedPositionNotFromTheStart', async () => {
    // a snapshot from 30 s ago that played from 70: the film is at 100 now, and the video is
    const r = await rig({ session: { state: state({ seq: 3, position: 70, atMs: Date.now() - 30_000 }) } })
    expect(r.video.seeks).toEqual([])
    r.engine.stop()
  })

  it('aCorrectiveSeekIsNotRepeatedWithinTheCooldown', async () => {
    const r = await rig()
    r.video.paused = false
    r.hear({ t: 'state', s: state({ seq: 4, position: 300, atMs: Date.now() }) })
    expect(r.video.seeks).toHaveLength(1)
    // the video does not follow (a slow seek): the next seeks wait for the cooldown
    r.video.base = 100
    await vi.advanceTimersByTimeAsync(SEEK_COOLDOWN_MS - 500)
    expect(r.video.seeks).toHaveLength(1)
    await vi.advanceTimersByTimeAsync(1_000)
    expect(r.video.seeks.length).toBeGreaterThan(1)
    r.engine.stop()
  })

  it('aVideoThatBuffersIsNotCorrected', async () => {
    const r = await rig()
    r.video.setBuffering(true)
    await vi.advanceTimersByTimeAsync(500)
    r.hear({ t: 'state', s: state({ seq: 4, position: 300, atMs: Date.now() }) })
    expect(r.video.seeks).toEqual([])
    r.engine.stop()
  })

  it('aPlayerStoppedByItsOwnIsLeftBe', async () => {
    const r = await rig()
    r.video.blocked = true
    r.video.paused = true
    r.hear({ t: 'state', s: state({ seq: 4, playing: true, position: 400, atMs: Date.now() }) })
    await vi.advanceTimersByTimeAsync(3_000)
    expect(r.video.plays).toBe(0)
    expect(r.video.seeks).toEqual([])
    r.engine.stop()
  })

  it('anotherTitleInTheStateMovesThePlayerOn', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, itemId: 8, position: 0 }) })
    expect(r.video.itemChanges).toEqual([8])
    r.engine.stop()
  })
})

describe('what this device does', () => {
  it('pausingPutsAStateWithTheNextSeqToTheRoomAndTheServer', async () => {
    const r = await rig()
    r.video.paused = true
    r.engine.transport({ kind: 'pause' })
    expect(r.sent).toHaveLength(1)
    const m = r.sent[0]!
    expect(m.t).toBe('state')
    if (m.t !== 'state') throw new Error('state')
    expect(m.s).toMatchObject({ itemId: 7, playing: false, by: 1, seq: 4, rate: 1 })
    expect(m.s.position).toBeCloseTo(100, 1)
    expect(r.puts).toEqual([m.s])
    r.engine.stop()
  })

  it('aSeekPutsTheTargetKeepingTheSharedPlayingState', async () => {
    const r = await rig()
    r.engine.transport({ kind: 'seek', to: 555 })
    const m = r.sent[0]!
    if (m.t !== 'state') throw new Error('state')
    expect(m.s).toMatchObject({ position: 555, playing: true, seq: 4 })
    // the seek in flight is not a drift to correct
    expect(r.video.seeks).toEqual([])
    r.engine.stop()
  })

  it('aStalePutAdoptsTheServersState', async () => {
    const r = await rig()
    const theirs = state({ seq: 4, playing: false, position: 250, by: 3 })
    r.put.next = async () => ({ state: theirs, stale: true })
    r.engine.transport({ kind: 'play' })
    await vi.advanceTimersByTimeAsync(10)
    expect(r.video.paused).toBe(true)
    expect(r.video.seeks).toEqual([250])
    r.engine.stop()
  })

  it('theNextEpisodeIsAnnouncedOnceAndOnlyWhenItIsNew', async () => {
    const r = await rig()
    await expect(r.engine.announceItem(8)).resolves.toEqual({ go: true })
    expect(r.sent).toHaveLength(1)
    expect(r.sent[0]).toMatchObject({ t: 'state', s: { itemId: 8, position: 0, playing: true, seq: 4 } })
    expect(r.puts.at(-1)).toMatchObject({ itemId: 8, seq: 4 })
    await r.engine.announceItem(8)
    expect(r.sent).toHaveLength(1)
    r.engine.stop()
  })

  it('aServerThatRefusesTheNextEpisodeHoldsEveryoneWhereTheyAre', async () => {
    const r = await rig()
    r.put.next = async () => {
      throw new ApiError(403, 'Эту серию нельзя включить: «Лиза» — не подходит по возрасту')
    }
    const got = await r.engine.announceItem(8)
    expect(got).toEqual({ go: false, reason: 'Эту серию нельзя включить: «Лиза» — не подходит по возрасту' })
    // nobody is sent to the refused title: the place held stays on the old one (and stops, see «the end of the title»)
    expect(r.sent.every((m) => m.t !== 'state' || m.s.itemId === 7)).toBe(true)
    r.sent.length = 0
    r.hear({ t: 'hello' })
    expect(r.sent[0]).toMatchObject({ s: { itemId: 7 } })
    r.engine.stop()
  })

  it('aServerOutOfReachDoesNotKeepThePlayerFromGoingOnTheRoomCarriesIt', async () => {
    const r = await rig()
    r.put.next = async () => {
      throw new ApiError(0, 'offline')
    }
    await expect(r.engine.announceItem(8)).resolves.toEqual({ go: true })
    expect(r.sent[0]).toMatchObject({ t: 'state', s: { itemId: 8 } })
    r.engine.stop()
  })

  it('aPlaceThatWasPutAtTheSameMomentIsAdoptedAndTheMoveTriedAgain', async () => {
    const r = await rig()
    const theirs = state({ seq: 4, by: 3, position: 130, playing: true })
    let n = 0
    r.put.next = async (s) => (++n === 1 ? { state: theirs, stale: true } : { state: s, stale: false })
    await expect(r.engine.announceItem(8)).resolves.toEqual({ go: true })
    expect(r.puts.map((p) => p.seq)).toEqual([4, 5])
    expect(r.sent.at(-1)).toMatchObject({ s: { itemId: 8, seq: 5 } })
    r.engine.stop()
  })

  it('helloIsAnsweredWithTheStateHeld', async () => {
    const r = await rig()
    r.hear({ t: 'hello' })
    expect(r.sent).toEqual([{ t: 'state', s: (r.engine as unknown as { shared: TogetherState }).shared }])
    r.engine.stop()
  })
})

describe('waiting', () => {
  it('somebodyElseBufferingPausesTheVideoAndNamesThemUntilReady', async () => {
    const r = await rig()
    r.hear({ t: 'wait', by: 2, waiting: true })
    expect(r.video.paused).toBe(true)
    expect(r.engine.view.waiting).toEqual({ names: ['Саша'], ids: [2], canStartWithout: false })
    r.hear({ t: 'wait', by: 2, waiting: false })
    expect(r.video.paused).toBe(false)
    await vi.advanceTimersByTimeAsync(200)
    expect(r.engine.view.waiting).toBeNull()
    r.engine.stop()
  })

  it('theWaitIsTakenBackWhenTheWaiterLeavesTheRoom', async () => {
    const r = await rig()
    r.hear({ t: 'wait', by: 2, waiting: true })
    r.handlers.onParticipants([{ identity: 'uПапа', name: 'Папа' }])
    expect(r.video.paused).toBe(false)
    r.engine.stop()
  })

  it('startWithoutHimAppearsAfterTwentySecondsAndGoesOnWithANewPlace', async () => {
    const r = await rig()
    r.hear({ t: 'wait', by: 2, waiting: true })
    await vi.advanceTimersByTimeAsync(19_000)
    expect(r.engine.view.waiting?.canStartWithout).toBe(false)
    await vi.advanceTimersByTimeAsync(1_500)
    expect(r.engine.view.waiting?.canStartWithout).toBe(true)
    r.engine.startWithout()
    expect(r.video.paused).toBe(false)
    expect(r.sent.at(-1)).toMatchObject({ t: 'state', s: { playing: true, by: 1 } })
    await vi.advanceTimersByTimeAsync(300)
    expect(r.engine.view.waiting).toBeNull()
    r.engine.stop()
  })

  it('ownBufferingOverASecondIsToldAndEndsWithThePlaceFirstThenReady', async () => {
    const r = await rig()
    r.video.setBuffering(true)
    await vi.advanceTimersByTimeAsync(600)
    expect(r.sent).toEqual([])
    await vi.advanceTimersByTimeAsync(600)
    expect(r.sent).toEqual([{ t: 'wait', by: 1, waiting: true }])
    r.sent.length = 0
    r.video.setBuffering(false)
    await vi.advanceTimersByTimeAsync(150)
    expect(r.sent.map((m) => m.t)).toEqual(['state', 'wait'])
    expect(r.sent[1]).toEqual({ t: 'wait', by: 1, waiting: false })
    r.engine.stop()
  })

  it('bufferingForLessThanASecondTellsNobody', async () => {
    const r = await rig()
    r.video.setBuffering(true)
    await vi.advanceTimersByTimeAsync(700)
    r.video.setBuffering(false)
    await vi.advanceTimersByTimeAsync(500)
    expect(r.sent).toEqual([])
    r.engine.stop()
  })

  it('aWaitThatEndsDoesNotLeaveEveryoneSeekingOverTheTimeItTook', async () => {
    // The loop to keep out (a seek that buffers, a wait that pauses all, a resume far behind the shared clock that
    // seeks again): B waits 8 s for A; A says «ready» with a new place; B resumes from where it was with no seek.
    const r = await rig()
    r.hear({ t: 'wait', by: 2, waiting: true })
    await vi.advanceTimersByTimeAsync(8_000)
    const held = r.video.position()
    // A's new place: where A is now, playing
    r.hear({ t: 'state', s: state({ seq: 4, position: held + 0.4, atMs: Date.now() }) })
    r.hear({ t: 'wait', by: 2, waiting: false })
    await vi.advanceTimersByTimeAsync(5_000)
    expect(r.video.seeks).toEqual([])
    r.engine.stop()
  })

  it('theFilmWaitsForThoseAskedWhoHaveNotComeUntilTheHostStarts', async () => {
    // seq 1: the host's opening place, paused; Саша (the host) is the other one here, Папа has not come
    const members = [member(1, 'Мама', 'joined'), member(2, 'Саша', 'joined'), member(3, 'Папа', 'invited')]
    const r = await rig({ members, session: { state: state({ seq: 1, playing: false, position: 100, by: 2 }) } })
    expect(r.video.paused).toBe(true)
    expect(r.engine.view.waiting?.names).toEqual(['Папа'])
    // he comes: the host starts it (this device is not the host: it waits for the state)
    r.engine.refresh({ id: 5, item: { id: 7, title: '', poster: '' }, host: { id: 2, name: 'Саша', avatar: '' }, members: [member(1, 'Мама'), member(2, 'Саша'), member(3, 'Папа')], state: state({ seq: 1, playing: false, position: 100, by: 2 }), serverMs: Date.now() })
    await vi.advanceTimersByTimeAsync(200)
    expect(r.engine.view.waiting).toBeNull()
    expect(r.sent.filter((m) => m.t === 'state')).toEqual([])
    r.hear({ t: 'state', s: state({ seq: 2, playing: true, position: 100, atMs: Date.now() }) })
    expect(r.video.paused).toBe(false)
    r.engine.stop()
  })

  it('theHostPutsItsOpeningPlacePausedAndStartsWhenEveryoneHasCome', async () => {
    const host = member(1, 'Мама', 'joined')
    const r = await rig({
      members: [host, member(2, 'Саша', 'invited')],
      session: { host: { id: 1, name: 'Мама', avatar: '' }, state: state({ seq: 0, playing: false, position: 0, by: 1 }) },
    })
    // the opening place went out at the start, paused (it was cleared from `sent` by the rig; the server has it)
    expect(r.puts[0]).toMatchObject({ seq: 1, playing: false, by: 1 })
    expect(r.video.paused).toBe(true)
    r.engine.refresh({ id: 5, item: { id: 7, title: '', poster: '' }, host: { id: 1, name: 'Мама', avatar: '' }, members: [host, member(2, 'Саша')], state: r.puts[0]!, serverMs: Date.now() })
    // he has come, but has not shown a picture yet: the host waits (see «arriving in a session that has not started»)
    r.hear({ t: 'wait', by: 2, waiting: false })
    await vi.advanceTimersByTimeAsync(200)
    expect(r.sent.at(-1)).toMatchObject({ t: 'state', s: { seq: 2, playing: true, by: 1 } })
    r.engine.stop()
  })
})

describe('voices', () => {
  it('anotherMembersSpeechDucksTheFilmAndLightsTheirName', async () => {
    const r = await rig()
    r.handlers.onParticipants([{ identity: 'uСаша', name: 'Саша' }])
    // a voice ducks the film once it has lasted 200 ms at the threshold (the readings come every 50 ms)
    for (let i = 0; i < 6; i++) {
      r.handlers.onLevels(0, { uСаша: 0.3 })
      await vi.advanceTimersByTimeAsync(50)
    }
    expect(r.video.gain).toBeLessThan(0.7)
    await vi.advanceTimersByTimeAsync(100)
    expect(r.video.gain).toBeCloseTo(10 ** (-24 / 20), 2)
    expect(r.engine.view.speaking).toEqual([2])
    // silence: the film comes back
    await vi.advanceTimersByTimeAsync(2_000)
    expect(r.video.gain).toBe(1)
    expect(r.engine.view.speaking).toEqual([])
    r.engine.stop()
  })

  it('aShortBurstOfAnotherVoiceDoesNotDuckTheFilm', async () => {
    const r = await rig()
    r.handlers.onParticipants([{ identity: 'uСаша', name: 'Саша' }])
    // 150 ms loud (a leak of the film through a microphone), then quiet
    for (let i = 0; i < 4; i++) {
      r.handlers.onLevels(0, { uСаша: i < 3 ? 0.3 : 0 })
      await vi.advanceTimersByTimeAsync(50)
    }
    await vi.advanceTimersByTimeAsync(2_000)
    expect(r.video.gain).toBe(1)
    r.engine.stop()
  })

  it('ownVoiceTurnsOwnFilmDownByHalfWhileTheMicrophoneIsOn', async () => {
    const r = await rig()
    r.handlers.onLevels(0.2, {})
    expect(r.engine.view.speaking).toEqual([1])
    await vi.advanceTimersByTimeAsync(250)
    expect(r.video.gain).toBeCloseTo(0.316, 2)
    r.engine.stop()
  })

  it('aMicrophoneThatIsNotAllowedIsToldAndTheFilmGoesOn', async () => {
    const r = await rig({ mic: false })
    expect(r.engine.view).toMatchObject({ micOn: false, micDenied: true, micHint: 1 })
    await r.engine.toggleMic()
    expect(r.engine.view.micHint).toBe(2)
    r.mic.allowed = true
    await r.engine.toggleMic()
    expect(r.engine.view).toMatchObject({ micOn: true, micDenied: false })
    r.engine.stop()
  })

  it('stoppingGivesTheFilmItsVolumeAndSpeedBack', async () => {
    const r = await rig()
    for (let i = 0; i < 6; i++) {
      r.handlers.onLevels(0, { uСаша: 0.3 })
      await vi.advanceTimersByTimeAsync(50)
    }
    await vi.advanceTimersByTimeAsync(100)
    expect(r.video.gain).toBeCloseTo(10 ** (-24 / 20), 2)
    r.engine.stop()
    expect(r.video.gain).toBe(1)
  })
})

describe('the balance', () => {
  const speakFor = async (r: Rig, ms: number) => {
    for (let t = 0; t < ms; t += 50) {
      r.handlers.onLevels(0, { uСаша: 0.3 })
      await vi.advanceTimersByTimeAsync(50)
    }
  }

  it('theRoomStartsAtTheBalanceTheViewerSetAndTheFilmDucksByIt', async () => {
    const r = await rig({ balance: 1 })
    expect(r.handlers.balance).toBe(1)
    r.handlers.onParticipants([{ identity: 'uСаша', name: 'Саша' }])
    await speakFor(r, 500)
    expect(r.video.gain).toBeCloseTo(10 ** (-44 / 20), 3)
    r.engine.stop()
  })

  it('movingTheSliderWhileSomebodySpeaksMovesTheFilmAndTheVoicesAtOnceWithoutReconnecting', async () => {
    const r = await rig()
    r.handlers.onParticipants([{ identity: 'uСаша', name: 'Саша' }])
    await speakFor(r, 500)
    expect(r.video.gain).toBeCloseTo(10 ** (-24 / 20), 3)
    r.engine.setBalance(0)
    expect(r.roomBalance).toHaveBeenLastCalledWith(0)
    await speakFor(r, 700)
    expect(r.video.gain).toBeCloseTo(0.5, 2)
    expect(r.ctl.joins).toBe(0)
    r.engine.stop()
  })
})

describe('reactions and captions', () => {
  it('aReactionFloatsForTwoSecondsOnEveryScreenOwnIncluded', async () => {
    const r = await rig()
    r.hear({ t: 'react', e: '😂', by: 2 })
    r.engine.react('👏')
    expect(r.sent).toEqual([{ t: 'react', e: '👏', by: 1 }])
    expect(r.engine.view.reactions.map((x) => x.emoji)).toEqual(['😂', '👏'])
    await vi.advanceTimersByTimeAsync(2_200)
    expect(r.engine.view.reactions).toEqual([])
    r.engine.stop()
  })

  it('whatAnotherProfileDidIsSaidForTwoSeconds', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, playing: false, by: 2 }) })
    expect(r.engine.view.caption).toMatchObject({ kind: 'pause', name: 'Саша', by: 2 })
    await vi.advanceTimersByTimeAsync(2_300)
    expect(r.engine.view.caption).toBeNull()
    // paused → paused at another place is a seek, and says so
    r.hear({ t: 'state', s: state({ seq: 5, playing: false, position: 900, by: 3 }) })
    expect(r.engine.view.caption).toMatchObject({ kind: 'seek', name: 'Папа' })
    r.engine.stop()
  })

  it('aSeekOfAnotherProfileIsCaptioned', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, position: 900, atMs: Date.now(), by: 3 }) })
    expect(r.engine.view.caption).toMatchObject({ kind: 'seek', name: 'Папа' })
    r.engine.stop()
  })
})

// ---------- the review's findings ----------

const states = (r: Rig) => r.sent.filter((m): m is Extract<TogetherMessage, { t: 'state' }> => m.t === 'state')
const waits = (r: Rig) => r.sent.filter((m) => m.t === 'wait')

describe('the end of the title', () => {
  it('aTitleThatEndedIsNotPlayedAgainOrSoughtBackWhileTheRoomsPlaceRunsOnPastTheEnd', async () => {
    const r = await rig()
    r.video.dur = 600
    r.video.finish()
    // the room's place: at 598.5 s and playing, so it is past the end a few seconds on
    r.hear({ t: 'state', s: state({ seq: 4, position: 598.5, atMs: Date.now() }) })
    await vi.advanceTimersByTimeAsync(10_000)
    expect(r.video.plays).toBe(0)
    expect(r.video.seeks).toEqual([])
    r.engine.stop()
  })

  it('aTitleThatEndedGoesBackWhenTheRoomSeeksBack', async () => {
    const r = await rig()
    r.video.dur = 600
    r.video.finish()
    r.hear({ t: 'state', s: state({ seq: 4, position: 100, atMs: Date.now() }) })
    expect(r.video.seeks).toEqual([100])
    await vi.advanceTimersByTimeAsync(2_000)
    expect(r.video.ended).toBe(false)
    expect(r.video.paused).toBe(false)
    r.engine.stop()
  })

  it('aRefusedNextEpisodePutsTheRoomsPlaceAtTheEndPausedAndNothingLoops', async () => {
    const r = await rig()
    r.video.dur = 600
    r.video.finish()
    r.put.next = async (s) => {
      if (s.itemId === 8) throw new ApiError(403, 'Эту серию нельзя включить')
      return { state: s, stale: false }
    }
    await expect(r.engine.announceItem(8)).resolves.toEqual({ go: false, reason: 'Эту серию нельзя включить' })
    const last = states(r).at(-1)!
    expect(last.s).toMatchObject({ itemId: 7, playing: false, by: 1 })
    expect(last.s.position).toBeGreaterThan(599)
    await vi.advanceTimersByTimeAsync(15_000)
    expect(r.video.plays).toBe(0)
    expect(r.video.seeks).toEqual([])
    r.engine.stop()
  })

  it('theSharedPlaceIsHeldToTheTitlesLengthSoASeekNeverGoesPastIt', async () => {
    const r = await rig()
    r.video.dur = 600
    r.video.base = 590
    r.video.at = Date.now()
    r.hear({ t: 'state', s: state({ seq: 4, position: 595, atMs: Date.now() - 30_000 }) })
    // 30 s on, the place would be 625: the title ends at 600, and the player holds a seek to its last half second
    expect(r.video.seeks).toEqual([599.5])
    r.engine.stop()
  })
})

describe('the first load', () => {
  it('isNotBufferingSoNoWaitGoesOutWhileTheFirstFrameIsOnItsWay', async () => {
    const r = await rig({ loading: true })
    r.video.setBuffering(true)
    await vi.advanceTimersByTimeAsync(5_000)
    expect(waits(r)).toEqual([])
    r.engine.stop()
  })

  it('aNewcomerFollowsTheServersPlaceAndNeverPutsItsOwnStartPosition', async () => {
    const r = await rig({ loading: true })
    r.video.setBuffering(true)
    await vi.advanceTimersByTimeAsync(4_000)
    // the first frame is up: it is at the place it was started at, four seconds behind the room
    r.video.loading = false
    r.video.setBuffering(false)
    await vi.advanceTimersByTimeAsync(500)
    expect(r.video.seeks).toHaveLength(1)
    expect(r.video.seeks[0]).toBeGreaterThan(104)
    expect(r.puts).toEqual([])
    expect(states(r)).toEqual([])
    expect(waits(r)).toEqual([])
    r.engine.stop()
  })

  it('bufferingBeforeTheRoomIsConnectedTellsNobodyAndDoesNotPutAPlaceWhenItEnds', async () => {
    const r = await rig({ room: 'late' })
    r.video.setBuffering(true)
    await vi.advanceTimersByTimeAsync(2_000)
    r.video.setBuffering(false)
    await vi.advanceTimersByTimeAsync(500)
    r.ctl.open()
    await vi.advanceTimersByTimeAsync(500)
    expect(waits(r)).toEqual([])
    expect(r.puts).toEqual([])
    r.engine.stop()
  })

  it('aWaitIsOnlyCountedOnceTheRoomTookIt', async () => {
    const r = await rig({ room: 'late' })
    r.video.setBuffering(true)
    await vi.advanceTimersByTimeAsync(3_000)
    r.ctl.open()
    await vi.advanceTimersByTimeAsync(500)
    expect(waits(r)).toEqual([{ t: 'wait', by: 1, waiting: true }])
    r.sent.length = 0
    r.video.setBuffering(false)
    await vi.advanceTimersByTimeAsync(300)
    expect(r.sent.map((m) => m.t)).toEqual(['state', 'wait'])
    r.engine.stop()
  })

  it('theServersPlaceIsAskedForAtTheStartNotOnlyTheJoinsOlderOne', async () => {
    const r = await rig()
    expect(r.ctl.gets).toBeGreaterThanOrEqual(1)
    r.engine.stop()
  })
})

describe('arriving in a session that has not started', () => {
  const opening = { state: state({ seq: 1, playing: false, position: 0, by: 2 }) }

  it('aGuestSaysItIsLoadingWhenConnectedAndReadyAtTheFirstFrame', async () => {
    const r = await rig({ loading: true, keepSent: true, session: opening })
    expect(waits(r)).toEqual([{ t: 'wait', by: 1, waiting: true }])
    r.sent.length = 0
    r.video.loading = false
    await vi.advanceTimersByTimeAsync(300)
    expect(r.sent).toEqual([{ t: 'wait', by: 1, waiting: false }])
    // and says so again to a newcomer who asks
    r.sent.length = 0
    r.hear({ t: 'hello' })
    expect(waits(r)).toEqual([{ t: 'wait', by: 1, waiting: false }])
    r.engine.stop()
  })

  it('aGuestWhoseFirstFrameCameBeforeTheRoomDidSaysReadyAtOnce', async () => {
    const r = await rig({ room: 'late', keepSent: true, session: opening })
    r.ctl.open()
    await vi.advanceTimersByTimeAsync(300)
    expect(waits(r)).toEqual([{ t: 'wait', by: 1, waiting: false }])
    r.engine.stop()
  })

  it('aGuestWhoJoinsAFilmUnderWaySaysNothingAboutItsLoading', async () => {
    const r = await rig({ loading: true, keepSent: true })
    r.video.loading = false
    await vi.advanceTimersByTimeAsync(500)
    expect(waits(r)).toEqual([])
    r.engine.stop()
  })

  it('theHostWaitsForAGuestWhoHasJoinedButShownNoPictureAndStartsWhenReady', async () => {
    const r = await rig({
      members: [member(1, 'Мама'), member(2, 'Саша')],
      session: { host: { id: 1, name: 'Мама', avatar: '' }, state: state({ seq: 0, playing: false, position: 0, by: 1 }) },
    })
    // joined on the server a moment ago: the host has heard nothing of his picture yet
    expect(r.engine.view.waiting?.names).toEqual(['Саша'])
    r.hear({ t: 'wait', by: 2, waiting: true })
    await vi.advanceTimersByTimeAsync(3_000)
    expect(states(r)).toEqual([])
    expect(r.video.paused).toBe(true)
    r.hear({ t: 'wait', by: 2, waiting: false })
    await vi.advanceTimersByTimeAsync(300)
    expect(states(r).at(-1)).toMatchObject({ s: { playing: true, by: 1 } })
    expect(r.engine.view.waiting).toBeNull()
    r.engine.stop()
  })

  it('theHostCarriesOnWithoutAGuestWhoNeverReportsAfterTwentySeconds', async () => {
    const r = await rig({
      members: [member(1, 'Мама'), member(2, 'Саша')],
      session: { host: { id: 1, name: 'Мама', avatar: '' }, state: state({ seq: 0, playing: false, position: 0, by: 1 }) },
    })
    await vi.advanceTimersByTimeAsync(19_000)
    expect(r.engine.view.waiting?.canStartWithout).toBe(false)
    await vi.advanceTimersByTimeAsync(2_000)
    expect(r.engine.view.waiting?.canStartWithout).toBe(true)
    r.engine.startWithout()
    expect(states(r).at(-1)).toMatchObject({ s: { playing: true, by: 1 } })
    r.engine.stop()
  })

  it('aHostWhoseOwnPlayerHasNoPictureYetStartsOnlyWhenItHas', async () => {
    const r = await rig({
      loading: true,
      members: [member(1, 'Мама'), member(2, 'Саша')],
      session: { host: { id: 1, name: 'Мама', avatar: '' }, state: state({ seq: 0, playing: false, position: 0, by: 1 }) },
    })
    r.hear({ t: 'wait', by: 2, waiting: false })
    await vi.advanceTimersByTimeAsync(500)
    expect(states(r)).toEqual([])
    r.video.loading = false
    await vi.advanceTimersByTimeAsync(300)
    expect(states(r).at(-1)).toMatchObject({ s: { playing: true, by: 1 } })
    r.engine.stop()
  })
})

describe('the room before the microphone', () => {
  it('worksWhileTheMicrophonePromptIsStillOpen', async () => {
    const r = await rig({ mic: 'pending', keepSent: true })
    expect(r.engine.view.link).toBe('connected')
    expect(r.sent).toContainEqual({ t: 'hello' })
    r.video.paused = true
    r.engine.transport({ kind: 'pause' })
    expect(states(r)).toHaveLength(1)
    expect(r.engine.view.micOn).toBe(false)
    expect(r.engine.view.micDenied).toBe(false)
    // the answer comes, long after
    r.mic.answer?.(true)
    await vi.advanceTimersByTimeAsync(10)
    expect(r.engine.view.micOn).toBe(true)
    r.engine.stop()
  })

  it('aRefusalThatComesLateIsToldThen', async () => {
    const r = await rig({ mic: 'pending' })
    r.mic.answer?.(false)
    await vi.advanceTimersByTimeAsync(10)
    expect(r.engine.view).toMatchObject({ micOn: false, micDenied: true, micHint: 1 })
    r.engine.stop()
  })
})

describe('a room that is not there', () => {
  it('aFirstJoinThatFailsIsTriedAgainAndAgainWithoutEnd', async () => {
    const r = await rig({ room: 'down' })
    expect(r.engine.view.link).toBe('lost')
    const first = r.ctl.joins
    await vi.advanceTimersByTimeAsync(120_000)
    expect(r.ctl.joins - first).toBeGreaterThanOrEqual(6)
    r.ctl.room = 'now'
    await vi.advanceTimersByTimeAsync(31_000)
    expect(r.engine.view.link).toBe('connected')
    r.engine.stop()
  })

  it('whileTheLinkIsLostTheServersPlaceIsAskedForEveryFiveSecondsAndFollowed', async () => {
    const r = await rig({ room: 'down' })
    const before = r.ctl.gets
    // the others paused at 300 s: only the server knows
    r.ctl.session.state = state({ seq: 4, playing: false, position: 300, by: 3 })
    await vi.advanceTimersByTimeAsync(5_500)
    expect(r.ctl.gets).toBeGreaterThan(before)
    expect(r.video.paused).toBe(true)
    expect(r.video.seeks).toEqual([300])
    const mid = r.ctl.gets
    await vi.advanceTimersByTimeAsync(10_000)
    expect(r.ctl.gets - mid).toBeGreaterThanOrEqual(2)
    r.engine.stop()
  })

  it('aLinkThatIsUpDoesNotPollTheServer', async () => {
    const r = await rig()
    const before = r.ctl.gets
    await vi.advanceTimersByTimeAsync(30_000)
    expect(r.ctl.gets).toBe(before)
    r.engine.stop()
  })

  it('aRoomThatReconnectsOnItsOwnTakesTheServersPlaceAgain', async () => {
    const r = await rig()
    r.handlers.onLink('reconnecting')
    expect(r.engine.view.link).toBe('reconnecting')
    r.ctl.session.state = state({ seq: 4, playing: false, position: 300, by: 3 })
    await vi.advanceTimersByTimeAsync(5_500)
    expect(r.video.paused).toBe(true)
    r.handlers.onLink('connected')
    expect(r.engine.view.link).toBe('connected')
    r.engine.stop()
  })
})

describe('two places at the same seq', () => {
  it('aStateTheServerSaysIsItsOwnWinsOverTheOneHeldAtTheSameSeq', async () => {
    const r = await rig()
    // B's, which the server turned down
    r.hear({ t: 'state', s: state({ seq: 4, playing: false, position: 200, by: 3 }) })
    expect(r.video.paused).toBe(true)
    // A's, the same seq, as it was sent: not the server's word
    r.hear({ t: 'state', s: state({ seq: 4, playing: true, position: 150, atMs: Date.now(), by: 2 }) })
    expect(r.video.paused).toBe(true)
    // A's again, as the server holds it, passed on by the one who lost
    r.hear({ t: 'state', s: state({ seq: 4, playing: true, position: 150, atMs: Date.now(), by: 2 }), server: true })
    expect(r.video.paused).toBe(false)
    await vi.advanceTimersByTimeAsync(300)
    expect(r.video.seeks.some((to) => Math.abs(to - 150) < 1)).toBe(true)
    r.engine.stop()
  })

  it('theLoserOfAPutPassesTheServersStateOnToTheRoom', async () => {
    const r = await rig()
    const theirs = state({ seq: 4, playing: false, position: 250, by: 3 })
    r.put.next = async () => ({ state: theirs, stale: true })
    r.engine.transport({ kind: 'seek', to: 500 })
    await vi.advanceTimersByTimeAsync(10)
    expect(r.sent.at(-1)).toEqual({ t: 'state', s: theirs, server: true })
    r.engine.stop()
  })

  it('aSnapshotFromTheServerAtTheSameSeqWinsToo', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, playing: false, position: 200, by: 3 }) })
    r.ctl.session.state = state({ seq: 4, playing: true, position: 150, atMs: Date.now(), by: 2 })
    await r.engine.resync()
    expect(r.video.paused).toBe(false)
    r.engine.stop()
  })
})

describe('after the network was out', () => {
  const offline = (r: Rig) => {
    r.put.next = async () => {
      throw new ApiError(0, 'offline')
    }
  }

  it('anActionWhileOfflineDoesNotUseUpASeqSoTheServersNewerPlaceIsTaken', async () => {
    const r = await rig()
    offline(r)
    r.video.paused = true
    r.engine.transport({ kind: 'pause' })
    await vi.advanceTimersByTimeAsync(10)
    // meanwhile somebody else moved the room on, later than the pause
    r.ctl.session.state = state({ seq: 4, playing: true, position: 900, atMs: Date.now() + 2_000, by: 3 })
    await r.engine.resync()
    expect(r.video.paused).toBe(false)
    await vi.advanceTimersByTimeAsync(300)
    expect(r.video.seeks).toEqual([900])
    r.engine.stop()
  })

  it('theLastActionOfAnOutageIsPutAgainOnTheNextSyncWhenItIsLaterThanTheServers', async () => {
    const r = await rig()
    offline(r)
    r.video.paused = true
    r.engine.transport({ kind: 'pause' })
    await vi.advanceTimersByTimeAsync(10)
    expect(r.puts.map((p) => p.seq)).toEqual([4])
    // the network is back; the server is where it was
    r.put.next = async (s) => ({ state: s, stale: false })
    await vi.advanceTimersByTimeAsync(6_000)
    // not bumped by the outage: the same seq, accepted now
    expect(r.puts.map((p) => p.seq)).toEqual([4, 4])
    expect(r.puts.at(-1)).toMatchObject({ playing: false })
    expect(r.video.paused).toBe(true)
    r.engine.stop()
  })

  it('aLaterPlaceOfAPeerTakenFromTheRoomMeanwhileDropsTheActionWaitingToBePutAgain', async () => {
    const r = await rig()
    offline(r)
    r.video.paused = true
    r.engine.transport({ kind: 'pause' })
    await vi.advanceTimersByTimeAsync(10)
    expect(r.puts.map((p) => p.seq)).toEqual([4])
    // the put failed but the room worked: a peer acted later, it came over the room, and the server holds it
    const theirs = state({ seq: 4, playing: true, position: 900, atMs: Date.now() + 2_000, by: 3 })
    r.hear({ t: 'state', s: theirs })
    r.ctl.session.state = theirs
    r.put.next = async (s) => ({ state: s, stale: false })
    await r.engine.resync()
    await vi.advanceTimersByTimeAsync(6_000)
    // the old pause is not put over the peer's later action, now or on a later poll
    expect(r.puts.map((p) => p.seq)).toEqual([4])
    expect(r.video.paused).toBe(false)
    expect(r.video.seeks).toEqual([900])
    r.engine.stop()
  })

  it('aPlaceOfAPeerOlderThanTheWaitingActionDoesNotDropIt', async () => {
    const r = await rig()
    offline(r)
    r.video.paused = true
    r.engine.transport({ kind: 'pause' })
    await vi.advanceTimersByTimeAsync(10)
    // the peer's put got through before the pause was made, with a seq above what this device held
    const theirs = state({ seq: 4, playing: true, position: 900, atMs: Date.now() - 5_000, by: 3 })
    r.hear({ t: 'state', s: theirs })
    r.ctl.session.state = theirs
    r.put.next = async (s) => ({ state: s, stale: false })
    await r.engine.resync()
    // the pause is the later action: put again, above the peer's seq
    expect(r.puts.map((p) => p.seq)).toEqual([4, 5])
    expect(r.puts.at(-1)).toMatchObject({ playing: false })
    r.engine.stop()
  })

  it('anActionWhileOfflineIsNotFoughtByTheEngine', async () => {
    const r = await rig()
    offline(r)
    r.video.paused = true
    r.engine.transport({ kind: 'pause' })
    await vi.advanceTimersByTimeAsync(4_000)
    expect(r.video.plays).toBe(0)
    r.engine.stop()
  })

  it('aPlaceTheServerHoldsThatIsLaterThanTheOutagesActionWins', async () => {
    const r = await rig()
    offline(r)
    r.video.paused = true
    r.engine.transport({ kind: 'pause' })
    await vi.advanceTimersByTimeAsync(10)
    r.put.next = async (s) => ({ state: s, stale: false })
    r.ctl.session.state = state({ seq: 4, playing: true, position: 900, atMs: Date.now() + 60_000, by: 3 })
    await vi.advanceTimersByTimeAsync(6_000)
    // the pause is not put over it
    expect(r.puts.map((p) => p.seq)).toEqual([4])
    expect(r.video.seeks).toEqual([900])
    r.engine.stop()
  })
})

describe("the viewer's own play and pause", () => {
  it('aPauseThatIsNotTheEnginesIsTheViewersAndGoesOutAndStays', async () => {
    const r = await rig()
    r.video.onEvent = (kind) => r.engine.transport({ kind })
    // a media key, a headset, the picture-in-picture window: the element pauses by itself
    r.video.port().pause()
    expect(states(r)).toHaveLength(1)
    expect(states(r)[0]!.s).toMatchObject({ playing: false, by: 1, seq: 4 })
    await vi.advanceTimersByTimeAsync(5_000)
    expect(r.video.plays).toBe(0)
    // and the viewer plays again
    r.video.port().play()
    expect(states(r).at(-1)!.s).toMatchObject({ playing: true, seq: 5 })
    r.engine.stop()
  })

  it("theEnginesOwnPauseAndPlayAreNotTheViewersAndAreNotPut", async () => {
    const r = await rig()
    r.video.onEvent = (kind) => r.engine.transport({ kind })
    r.hear({ t: 'wait', by: 2, waiting: true })
    expect(r.video.paused).toBe(true)
    r.hear({ t: 'wait', by: 2, waiting: false })
    expect(r.video.paused).toBe(false)
    r.hear({ t: 'state', s: state({ seq: 4, playing: false, position: 300, by: 2 }) })
    expect(r.video.paused).toBe(true)
    expect(states(r)).toEqual([])
    expect(r.puts).toEqual([])
    r.engine.stop()
  })

  it('aPauseOfAPlayerThatIsStoppedByItsOwnIsNotPut', async () => {
    const r = await rig()
    r.video.onEvent = (kind) => r.engine.transport({ kind })
    r.video.blocked = true
    r.video.port().pause()
    expect(states(r)).toEqual([])
    r.engine.stop()
  })
})

describe('the speed nudge', () => {
  it('isAppliedAgainAfterTheSourceWasAttachedAgain', async () => {
    const r = await rig()
    r.hear({ t: 'state', s: state({ seq: 4, position: r.video.position() + 0.5, atMs: Date.now() }) })
    expect(r.video.rate).toBe(1.05)
    // a part switch or a restarted transcode: the element is back at 1
    r.video.reload()
    expect(r.video.rate).toBe(1)
    await vi.advanceTimersByTimeAsync(300)
    expect(r.video.rate).toBe(1.05)
    r.engine.stop()
  })
})

describe('profiles told apart by identity', () => {
  const twins = [member(1, 'Мама'), member(2, 'Саша'), member(4, 'Саша')]

  it('aWaiterWhoLeavesTheRoomIsNotWaitedForEvenWhenAnotherProfileHasTheSameName', async () => {
    const r = await rig({ members: twins })
    r.hear({ t: 'wait', by: 2, waiting: true }, 'Саша', 'uA')
    r.hear({ t: 'wait', by: 4, waiting: true }, 'Саша', 'uB')
    expect(r.engine.view.waiting?.names).toEqual(['Саша', 'Саша'])
    // the first one is gone from the room, the second is not
    r.handlers.onParticipants([{ identity: 'uB', name: 'Саша' }])
    expect(r.engine.view.waiting?.names).toEqual(['Саша'])
    expect(r.video.paused).toBe(true)
    r.engine.stop()
  })

  it('theOneSpeakingIsFoundByIdentityWhenTwoProfilesShareAName', async () => {
    const r = await rig({ members: twins })
    r.handlers.onParticipants([
      { identity: 'uA', name: 'Саша' },
      { identity: 'uB', name: 'Саша' },
    ])
    // uB has said which profile it is (a reaction carries it)
    r.hear({ t: 'react', e: '👏', by: 4 }, 'Саша', 'uB')
    r.handlers.onLevels(0, { uB: 0.3 })
    expect(r.engine.view.speaking).toEqual([4])
    r.engine.stop()
  })
})

describe('a room that is not listed yet', () => {
  it('aMessageFromSomebodyTheRoomHasNotListedYetIsHeardAndTheirWaitStandsUntilTheyLeave', async () => {
    const r = await rig()
    // the data came before the room knew who sent it: no identity, the profile is in `by`
    r.handlers.onMessage({ t: 'wait', by: 2, waiting: true }, { identity: '', name: '' })
    expect(r.video.paused).toBe(true)
    expect(r.engine.view.waiting?.names).toEqual(['Саша'])
    // the room lists them a moment later: still waited for
    r.handlers.onParticipants([{ identity: 'uA', name: 'Саша' }])
    expect(r.engine.view.waiting?.names).toEqual(['Саша'])
    // and gone when they leave
    r.handlers.onParticipants([])
    expect(r.engine.view.waiting).toBeNull()
    r.engine.stop()
  })

  it('aNewcomerWhoAppearsInTheRoomIsToldThePlaceAndWhetherThisDeviceIsReady', async () => {
    const opening = { state: state({ seq: 1, playing: false, position: 0, by: 2 }) }
    const r = await rig({ keepSent: true, session: opening })
    r.sent.length = 0
    // their own hello may be lost: the data of a device that has just joined can come before the room lists it
    r.handlers.onParticipants([{ identity: 'uПапа', name: 'Папа' }])
    expect(r.sent).toContainEqual({ t: 'state', s: expect.objectContaining({ seq: 1 }) })
    expect(r.sent).toContainEqual({ t: 'wait', by: 1, waiting: false })
    // the same device listed again is not told twice
    r.sent.length = 0
    r.handlers.onParticipants([{ identity: 'uПапа', name: 'Папа' }])
    expect(r.sent).toEqual([])
    r.engine.stop()
  })
})

describe('voice diagnostics', () => {
  it('aRoomReportGoesToTheServerUnderTheSessionsId', async () => {
    const r = await rig()
    expect(r.handlers.onDiag).toBeTypeOf('function')
    r.handlers.onDiag?.({ platform: 'web', voices: [{ jbMs: 40 }] })
    await vi.advanceTimersByTimeAsync(0)
    expect(r.diags).toEqual([[5, { platform: 'web', voices: [{ jbMs: 40 }] }]])
  })
})
