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

const ME = { id: 1, name: 'Мама' }
const member = (id: number, name: string, status: TogetherMember['status'] = 'joined'): TogetherMember => ({ id, name, avatar: 'grad-1', status })
const state = (over: Partial<TogetherState> = {}): TogetherState => ({ itemId: 7, position: 100, rate: 1, playing: true, atMs: Date.now(), by: 2, seq: 3, ...over })

interface Rig {
  engine: TogetherEngine
  video: FakeVideo
  sent: TogetherMessage[]
  puts: TogetherState[]
  handlers: RoomHandlers
  setMic: ReturnType<typeof vi.fn>
  put: { next: (s: TogetherState) => Promise<{ state: TogetherState; stale: boolean }> }
  hear: (m: TogetherMessage, name?: string) => void
}

async function rig(over: { session?: Partial<TogetherSession>; members?: TogetherMember[]; micOn?: boolean } = {}): Promise<Rig> {
  const video = new FakeVideo()
  const sent: TogetherMessage[] = []
  const puts: TogetherState[] = []
  const put = { next: async (s: TogetherState) => ({ state: s, stale: false }) }
  let handlers!: RoomHandlers
  const setMic = vi.fn(async (on: boolean) => on)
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
  const api: TogetherApi = {
    putState: async (_id, s) => {
      puts.push(s)
      return put.next(s)
    },
    getSession: async () => session,
    clock: async () => ({ serverMs: Date.now() }),
    join: async () => join,
  }
  const engine = new TogetherEngine({
    join,
    me: ME,
    port: video.port(),
    api,
    connect: async (_url, _token, h) => {
      handlers = h
      return { micOn: over.micOn ?? true, setMic, disconnect: vi.fn(), send: (m) => sent.push(m) }
    },
  })
  await engine.start(join.rtc)
  // the clock pings (5 of them, 150 ms apart) are in
  await vi.advanceTimersByTimeAsync(800)
  sent.length = 0
  return { engine, video, sent, puts, handlers, setMic, put, hear: (m, name = 'Саша') => handlers.onMessage(m, { identity: 'u' + name, name }) }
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
    // nothing went to the room and the place held is the old one
    expect(r.sent).toEqual([])
    r.hear({ t: 'hello' })
    expect(r.sent[0]).toMatchObject({ s: { itemId: 7, seq: 3 } })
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
    expect(r.engine.view.waiting).toEqual({ names: ['Саша'], canStartWithout: false })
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
    await vi.advanceTimersByTimeAsync(200)
    expect(r.sent.at(-1)).toMatchObject({ t: 'state', s: { seq: 2, playing: true, by: 1 } })
    r.engine.stop()
  })
})

describe('voices', () => {
  it('anotherMembersSpeechDucksTheFilmAndLightsTheirName', async () => {
    const r = await rig()
    for (let i = 0; i < 4; i++) {
      r.handlers.onLevels(0, { Саша: 0.3 })
      await vi.advanceTimersByTimeAsync(50)
    }
    expect(r.video.gain).toBeLessThan(0.7)
    await vi.advanceTimersByTimeAsync(100)
    expect(r.video.gain).toBeCloseTo(0.251, 2)
    expect(r.engine.view.speaking).toEqual(['Саша'])
    // silence: the film comes back
    await vi.advanceTimersByTimeAsync(2_000)
    expect(r.video.gain).toBe(1)
    expect(r.engine.view.speaking).toEqual([])
    r.engine.stop()
  })

  it('ownVoiceTurnsOwnFilmDownByHalfWhileTheMicrophoneIsOn', async () => {
    const r = await rig()
    r.handlers.onLevels(0.2, {})
    expect(r.engine.view.speaking).toEqual(['Мама'])
    await vi.advanceTimersByTimeAsync(250)
    expect(r.video.gain).toBeCloseTo(0.5, 1)
    r.engine.stop()
  })

  it('aMicrophoneThatIsNotAllowedIsToldAndTheFilmGoesOn', async () => {
    const r = await rig({ micOn: false })
    expect(r.engine.view).toMatchObject({ micOn: false, micDenied: true, micHint: 1 })
    r.setMic.mockResolvedValueOnce(false)
    await r.engine.toggleMic()
    expect(r.engine.view.micHint).toBe(2)
    await r.engine.toggleMic()
    expect(r.engine.view).toMatchObject({ micOn: true, micDenied: false })
    r.engine.stop()
  })

  it('stoppingGivesTheFilmItsVolumeAndSpeedBack', async () => {
    const r = await rig()
    r.handlers.onLevels(0, { Саша: 0.3 })
    await vi.advanceTimersByTimeAsync(300)
    r.engine.stop()
    expect(r.video.gain).toBe(1)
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
    expect(r.engine.view.caption).toMatchObject({ kind: 'pause', name: 'Саша' })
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
