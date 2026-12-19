// The voice room's client against a stand-in for the voice library: it hands the room over as soon as the room is
// joined (the microphone's prompt may stay open for ever), and it wakes the page's audio when the microphone is
// pressed (Safari keeps it suspended until a tap).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const room = {
  state: 'connected',
  remoteParticipants: new Map(),
  localParticipant: { setMicrophoneEnabled: vi.fn(), publishData: vi.fn(async () => undefined) },
  on: vi.fn(),
  connect: vi.fn(async () => undefined),
  disconnect: vi.fn(async () => undefined),
  startAudio: vi.fn(async () => undefined),
}
room.on.mockImplementation(() => room)

vi.mock('livekit-client', () => ({
  ConnectionState: { Connected: 'connected' },
  Room: class {
    constructor() {
      return room
    }
  },
  RoomEvent: { DataReceived: 'dataReceived', TrackSubscribed: 'trackSubscribed', TrackUnsubscribed: 'trackUnsubscribed' },
  Track: { Kind: { Audio: 'audio' } },
}))

const resume = vi.fn(async () => undefined)
const param = () => ({ value: 0, setTargetAtTime: vi.fn() })
const nodes = {
  gains: [] as { gain: ReturnType<typeof param>; connect: ReturnType<typeof vi.fn>; disconnect: ReturnType<typeof vi.fn> }[],
  limiters: [] as { connect: ReturnType<typeof vi.fn>; threshold: { value: number }; ratio: { value: number }; attack: { value: number } }[],
}
class FakeAudioContext {
  resume = resume
  close = vi.fn(async () => undefined)
  currentTime = 0
  destination = { id: 'speakers' }
  createGain() {
    const g = { gain: param(), connect: vi.fn(), disconnect: vi.fn() }
    nodes.gains.push(g)
    return g
  }
  createDynamicsCompressor() {
    const l = { connect: vi.fn(), disconnect: vi.fn(), threshold: { value: 0 }, knee: { value: 0 }, ratio: { value: 0 }, attack: { value: 0 }, release: { value: 0 } }
    nodes.limiters.push(l)
    return l
  }
  createMediaStreamSource() {
    return { connect: vi.fn(), disconnect: vi.fn() }
  }
  createAnalyser() {
    return { fftSize: 0, getFloatTimeDomainData: vi.fn() }
  }
}
class FakeMediaStream {}

import { connectRoom } from '../roomClient'

const handlers = { onMessage: vi.fn(), onLevels: vi.fn(), onParticipants: vi.fn(), onLink: vi.fn() }

describe('connectRoom', () => {
  beforeEach(() => {
    vi.stubGlobal('AudioContext', FakeAudioContext)
    vi.stubGlobal('MediaStream', FakeMediaStream)
    nodes.gains.length = 0
    nodes.limiters.length = 0
    resume.mockClear()
    room.localParticipant.setMicrophoneEnabled.mockReset()
  })
  afterEach(() => vi.unstubAllGlobals())

  it('handsTheRoomOverWithoutWaitingForTheMicrophone', async () => {
    // a prompt nobody answers
    room.localParticipant.setMicrophoneEnabled.mockReturnValue(new Promise(() => {}))
    const handle = await Promise.race([connectRoom('http://x', 't', handlers), new Promise<'stuck'>((r) => setTimeout(() => r('stuck'), 200))])
    expect(handle).not.toBe('stuck')
    expect(room.localParticipant.setMicrophoneEnabled).not.toHaveBeenCalled()
    if (handle !== 'stuck') {
      // and the data channel works at once
      expect(handle.send({ t: 'hello' })).toBe(true)
      handle.disconnect()
    }
  })

  it('hearsDataFromASenderTheRoomHasNotListedYet', async () => {
    const heard = vi.fn()
    const handle = await connectRoom('http://x', 't', { ...handlers, onMessage: heard })
    const on = room.on.mock.calls.find((c) => c[0] === 'dataReceived')![1] as (payload: Uint8Array, p?: { identity: string; name?: string }) => void
    const bytes = new TextEncoder().encode(JSON.stringify({ t: 'hello' }))
    on(bytes, { identity: 'uA', name: 'Саша' })
    on(bytes, undefined)
    expect(heard).toHaveBeenNthCalledWith(1, { t: 'hello' }, { identity: 'uA', name: 'Саша' })
    expect(heard).toHaveBeenNthCalledWith(2, { t: 'hello' }, { identity: '', name: '' })
    handle.disconnect()
  })

  it('tellsWhetherAMessageWentOut', async () => {
    const handle = await connectRoom('http://x', 't', handlers)
    room.state = 'disconnected'
    expect(handle.send({ t: 'hello' })).toBe(false)
    room.state = 'connected'
    handle.disconnect()
    expect(handle.send({ t: 'hello' })).toBe(false)
  })

  it('wakesThePagesAudioWhenTheMicrophoneIsPressed', async () => {
    room.localParticipant.setMicrophoneEnabled.mockResolvedValue(undefined)
    const handle = await connectRoom('http://x', 't', handlers)
    resume.mockClear()
    await handle.setMic(false)
    expect(resume).toHaveBeenCalled()
    handle.disconnect()
  })

  describe('the others voices', () => {
    const subscribe = () => {
      const on = room.on.mock.calls.filter((c) => c[0] === 'trackSubscribed').at(-1)![1] as (track: unknown, pub: unknown, p: { identity: string }) => void
      const el = document.createElement('audio')
      const track = { kind: 'audio', sid: 'T1', mediaStreamTrack: {}, attach: () => el, detach: () => [el], getRTCStatsReport: async () => undefined }
      on(track, {}, { identity: 'uA' })
      return el
    }

    it('playThroughAGainAtTheBalanceAndALimiterBeforeTheSpeakersWhileTheElementIsSilent', async () => {
      const handle = await connectRoom('http://x', 't', { ...handlers, balance: 1 })
      const el = subscribe()
      expect(el.muted).toBe(true)
      const [limiter] = nodes.limiters
      expect(limiter!.connect).toHaveBeenCalledWith({ id: 'speakers' })
      expect(limiter!.ratio.value).toBeGreaterThanOrEqual(10)
      expect(limiter!.attack.value).toBeLessThanOrEqual(0.01)
      const voice = nodes.gains.find((g) => g.gain.value > 0)!
      expect(voice.gain.value).toBeCloseTo(10 ** (10 / 20), 6)
      expect(voice.connect).toHaveBeenCalledWith(limiter)
      handle.disconnect()
    })

    it('takeANewBalanceAtOnceWithoutReconnectingAndAVoiceThatComesLaterStartsAtIt', async () => {
      const handle = await connectRoom('http://x', 't', handlers)
      const joins = room.connect.mock.calls.length
      subscribe()
      const first = nodes.gains.find((g) => g.gain.value > 0)!
      expect(first.gain.value).toBeCloseTo(10 ** (4 / 20), 6)
      handle.setBalance(0)
      expect(first.gain.setTargetAtTime).toHaveBeenLastCalledWith(expect.closeTo(10 ** (-2 / 20), 6), 0, expect.any(Number))
      expect(room.connect.mock.calls.length).toBe(joins)
      subscribe()
      const later = nodes.gains.filter((g) => g.gain.value > 0).at(-1)!
      expect(later.gain.value).toBeCloseTo(10 ** (-2 / 20), 6)
      handle.disconnect()
    })
  })
})
