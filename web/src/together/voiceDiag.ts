// The voice's diagnostics (POST /api/me/together/{id}/diag, one log line on the server per report): what the page's
// audio and the room's connection look like every few seconds, so a delay heard in a real test can be placed (the
// network's round trip, the jitter buffer, the playout, the device's output) without anyone opening dev tools.
// Built from the WebRTC stats of the voices' receivers and the microphone's sender; nothing here names anybody.

/** How often a report goes (ms); the server takes one per profile every few seconds. */
export const DIAG_EVERY_MS = 5_000

/** Milliseconds between 1900 (the NTP epoch) and 1970. */
const NTP_UNIX_MS = 2_208_988_800_000

/** One incoming voice over the report's window: the means of the jitter buffer's and the playout's delay (ms). */
export interface VoiceDiagIn {
  jbMs?: number
  jbTargetMs?: number
  playoutMs?: number
  /** Now minus estimatedPlayoutTimestamp: mouth (as the sender stamped it) to playout, if both clocks keep time. */
  e2eMs?: number
  lost?: number
  concealed?: number
  samples?: number
  emitted?: number
}

/** The report, as the server takes it (internal/api/together_diag.go). */
export interface VoiceDiag {
  platform: 'web'
  in?: string
  out?: string
  mode?: string
  vp?: string
  cand?: string
  proto?: string
  echoIn?: boolean
  echoOn?: boolean
  /** The microphone's echo return loss and its enhancement (dB), where the browser gives them. */
  erl?: number
  erle?: number
  rate?: number
  ioMs?: number
  inLatMs?: number
  outLatMs?: number
  rttMs?: number
  outPackets?: number
  outRttMs?: number
  voices: VoiceDiagIn[]
}

/** A stats report as the tests and the browser both give it. */
export interface StatsLike {
  forEach(f: (s: unknown) => void): void
  get(id: string): unknown
}

type Stat = Record<string, unknown> & { id: string; type: string }

const num = (v: unknown): number | undefined => (typeof v === 'number' && Number.isFinite(v) ? v : undefined)
const word = (v: unknown): string | undefined => (typeof v === 'string' && /^[A-Za-z0-9._-]{1,40}$/.test(v) ? v : undefined)
/** The non-negative value, rounded to 0.1 (a report stays small). */
const ms = (v: number | undefined): number | undefined => (v === undefined || v < 0 ? undefined : Math.round(v * 10) / 10)
const secToMs = (v: unknown): number | undefined => {
  const s = num(v)
  return s === undefined ? undefined : ms(s * 1000)
}

function all(r: StatsLike, type: string): Stat[] {
  const out: Stat[] = []
  r.forEach((s) => {
    if ((s as Stat).type === type) out.push(s as Stat)
  })
  return out
}

/** The running counters of one receiver, kept to take the next window's means from. */
export interface InboundTotals {
  jbDelay: number
  jbTarget: number
  emitted: number
  playout: number
  playoutSamples: number
}

/** The selected candidate pair of a report: the local candidate's type and protocol and its round trip (ms). */
export function selectedPair(r: StatsLike): { cand?: string; proto?: string; rttMs?: number } {
  const transport = all(r, 'transport')[0]
  const pairs = all(r, 'candidate-pair')
  const pair =
    (typeof transport?.selectedCandidatePairId === 'string' ? (r.get(transport.selectedCandidatePairId) as Stat | undefined) : undefined) ??
    pairs.find((p) => p.nominated === true && p.state === 'succeeded') ??
    pairs.find((p) => p.selected === true)
  if (!pair) return {}
  const local = typeof pair.localCandidateId === 'string' ? (r.get(pair.localCandidateId) as Stat | undefined) : undefined
  return { cand: word(local?.candidateType), proto: word(local?.protocol), rttMs: secToMs(pair.currentRoundTripTime) }
}

/** One voice's receiver report against the totals of the last one (absent: the means are of the whole call so far). */
export function inbound(r: StatsLike, prev: InboundTotals | undefined, nowMs: number): { voice: VoiceDiagIn; totals: InboundTotals } | undefined {
  const rtp = all(r, 'inbound-rtp').find((s) => s.kind === 'audio')
  if (!rtp) return undefined
  const playout = typeof rtp.playoutId === 'string' ? (r.get(rtp.playoutId) as Stat | undefined) : all(r, 'media-playout')[0]
  const totals: InboundTotals = {
    jbDelay: num(rtp.jitterBufferDelay) ?? 0,
    jbTarget: num(rtp.jitterBufferTargetDelay) ?? 0,
    emitted: num(rtp.jitterBufferEmittedCount) ?? 0,
    playout: num(playout?.totalPlayoutDelay) ?? 0,
    playoutSamples: num(playout?.totalSamplesCount) ?? 0,
  }
  const p = prev ?? { jbDelay: 0, jbTarget: 0, emitted: 0, playout: 0, playoutSamples: 0 }
  const dEmitted = totals.emitted - p.emitted
  const dSamples = totals.playoutSamples - p.playoutSamples
  const mean = (d: number, n: number) => (n > 0 ? ms((d / n) * 1000) : undefined)
  const est = num(rtp.estimatedPlayoutTimestamp)
  // the NTP epoch per the spec; a browser that gives it in Unix time is taken as it is
  const e2e = est === undefined || est <= 0 ? undefined : nowMs + (est > NTP_UNIX_MS ? NTP_UNIX_MS : 0) - est
  const voice: VoiceDiagIn = {
    jbMs: mean(totals.jbDelay - p.jbDelay, dEmitted),
    jbTargetMs: mean(totals.jbTarget - p.jbTarget, dEmitted),
    playoutMs: playout ? mean(totals.playout - p.playout, dSamples) : undefined,
    e2eMs: e2e === undefined || Math.abs(e2e) > 600_000 ? undefined : Math.round(e2e),
    lost: num(rtp.packetsLost),
    concealed: num(rtp.concealedSamples),
    samples: num(rtp.totalSamplesReceived),
    emitted: num(rtp.jitterBufferEmittedCount),
  }
  return { voice, totals }
}

/** The microphone's sender report: packets sent, the round trip the far end's receiver reports gave, and the echo
 * canceller's return loss and its enhancement (dB, the media source's) where the browser gives them. */
export function outbound(r: StatsLike): { outPackets?: number; outRttMs?: number; erl?: number; erle?: number } {
  const rtp = all(r, 'outbound-rtp').find((s) => s.kind === 'audio')
  const remote = all(r, 'remote-inbound-rtp').find((s) => s.kind === 'audio')
  const source = all(r, 'media-source').find((s) => s.kind === 'audio')
  const db = (v: unknown) => {
    const n = num(v)
    return n === undefined || Math.abs(n) > 200 ? undefined : Math.round(n * 10) / 10
  }
  return {
    outPackets: num(rtp?.packetsSent),
    outRttMs: secToMs(remote?.roundTripTime),
    erl: db(source?.echoReturnLoss),
    erle: db(source?.echoReturnLossEnhancement),
  }
}

/** The page's own audio: its context's rate and latencies, the microphone's settings. */
export function device(ctx: AudioContext | undefined, mic: MediaStreamTrack | undefined): Partial<VoiceDiag> {
  const s = (mic?.getSettings?.() ?? {}) as MediaTrackSettings & { latency?: number }
  return {
    rate: num(ctx?.sampleRate),
    ioMs: secToMs(ctx?.baseLatency),
    outLatMs: secToMs((ctx as (AudioContext & { outputLatency?: number }) | undefined)?.outputLatency),
    inLatMs: secToMs(s.latency),
    echoIn: typeof s.echoCancellation === 'boolean' ? s.echoCancellation : undefined,
  }
}

/** Drops the absent fields: what goes is only what was read. */
export function compact<T extends object>(o: T): T {
  return Object.fromEntries(Object.entries(o).filter(([, v]) => v !== undefined)) as T
}
