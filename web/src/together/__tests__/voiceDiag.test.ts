// The voice's diagnostics from WebRTC stats reports: the window's means of the jitter buffer and the playout, the
// estimated mouth-to-ear, the selected candidate pair, the sender's packets and round trip.
import { describe, expect, it } from 'vitest'
import { compact, device, inbound, outbound, selectedPair, type StatsLike } from '../voiceDiag'

const report = (...stats: Record<string, unknown>[]): StatsLike => {
  const m = new Map(stats.map((s) => [s.id as string, s]))
  return { forEach: (f: (s: unknown) => void) => m.forEach((s) => f(s)), get: (id: string) => m.get(id) }
}

const NTP = 2_208_988_800_000
const transport = { id: 'T', type: 'transport', selectedCandidatePairId: 'P' }
const pair = { id: 'P', type: 'candidate-pair', localCandidateId: 'L', currentRoundTripTime: 0.0124, nominated: true, state: 'succeeded' }
const local = { id: 'L', type: 'local-candidate', candidateType: 'host', protocol: 'udp' }
const rtp = (o: Record<string, unknown>) => ({ id: 'I', type: 'inbound-rtp', kind: 'audio', playoutId: 'PO', ...o })
const playout = (o: Record<string, unknown>) => ({ id: 'PO', type: 'media-playout', ...o })

describe('voiceDiag', () => {
  it('takesTheWindowsMeansFromTheLastTotals', () => {
    const now = 1_700_000_000_000
    // jitterBufferDelay and totalPlayoutDelay are seconds summed over the samples: 4 800 s over 48 000 is 100 ms each
    const first = inbound(
      report(
        rtp({ jitterBufferDelay: 4_800, jitterBufferTargetDelay: 2_400, jitterBufferEmittedCount: 48_000, estimatedPlayoutTimestamp: NTP + now - 2_100 }),
        playout({ totalPlayoutDelay: 9_600, totalSamplesCount: 48_000 }),
      ),
      undefined,
      now,
    )
    expect(first?.voice).toMatchObject({ jbMs: 100, jbTargetMs: 50, playoutMs: 200, e2eMs: 2_100, emitted: 48_000 })
    // the next window: the buffer grew to 2 s
    const next = inbound(
      report(
        rtp({ jitterBufferDelay: 4_800 + 96_000, jitterBufferTargetDelay: 4_800, jitterBufferEmittedCount: 96_000, packetsLost: 3, concealedSamples: 960, totalSamplesReceived: 96_000 }),
        playout({ totalPlayoutDelay: 19_200, totalSamplesCount: 96_000 }),
      ),
      first?.totals,
      now + 5_000,
    )
    expect(compact(next!.voice)).toEqual({ jbMs: 2000, jbTargetMs: 50, playoutMs: 200, lost: 3, concealed: 960, samples: 96_000, emitted: 96_000 })
  })

  it('leavesOutWhatTheBrowserDoesNotGive', () => {
    const got = inbound(report(rtp({ playoutId: undefined, jitterBufferEmittedCount: 0 })), undefined, 0)
    expect(compact(got!.voice)).toEqual({ emitted: 0 })
    expect(inbound(report({ id: 'V', type: 'inbound-rtp', kind: 'video' }), undefined, 0)).toBeUndefined()
  })

  it('readsTheSelectedPairAndTheSender', () => {
    expect(selectedPair(report(transport, pair, local))).toEqual({ cand: 'host', proto: 'udp', rttMs: 12.4 })
    // no transport: the nominated pair
    expect(selectedPair(report(pair, { ...local, candidateType: 'relay', protocol: 'tcp' }))).toEqual({ cand: 'relay', proto: 'tcp', rttMs: 12.4 })
    expect(selectedPair(report())).toEqual({})
    const sender = report(
      { id: 'O', type: 'outbound-rtp', kind: 'audio', packetsSent: 2500 },
      { id: 'R', type: 'remote-inbound-rtp', kind: 'audio', roundTripTime: 0.015 },
      { id: 'S', type: 'media-source', kind: 'audio', echoReturnLoss: -3.04, echoReturnLossEnhancement: 18.26 },
    )
    expect(outbound(sender)).toEqual({ outPackets: 2500, outRttMs: 15, erl: -3, erle: 18.3 })
  })

  it('readsThePagesAudio', () => {
    const ctx = { sampleRate: 48_000, baseLatency: 0.01, outputLatency: 0.0425 } as unknown as AudioContext
    const mic = { getSettings: () => ({ echoCancellation: true, latency: 0.01 }) } as unknown as MediaStreamTrack
    expect(compact(device(ctx, mic))).toEqual({ rate: 48_000, ioMs: 10, outLatMs: 42.5, inLatMs: 10, echoIn: true })
    expect(compact(device(undefined, undefined))).toEqual({})
  })
})
