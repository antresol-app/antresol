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
  RoomEvent: { DataReceived: 'dataReceived' },
  Track: { Kind: { Audio: 'audio' } },
}))

const resume = vi.fn(async () => undefined)
class FakeAudioContext {
  resume = resume
  close = vi.fn(async () => undefined)
}

import { connectRoom } from '../roomClient'

const handlers = { onMessage: vi.fn(), onLevels: vi.fn(), onParticipants: vi.fn(), onLink: vi.fn() }

describe('connectRoom', () => {
  beforeEach(() => {
    vi.stubGlobal('AudioContext', FakeAudioContext)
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
})
