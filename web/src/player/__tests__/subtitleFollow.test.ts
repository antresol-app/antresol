import { describe, expect, it } from 'vitest'
import { CAPS_HEADER, followSubtitles } from '../subtitleFollow'
import { SUB_MAX_FAILURES, subBackoffMs, subRetryable, type Cue } from '../timeline'

const vtt = (text: string) => `WEBVTT\n\n00:00.000 --> 00:30.000\n${text}\n`
const partial = (text: string) => new Response(vtt(text), { status: 200, headers: { 'X-Vault-Partial': '1', 'Retry-After': '5' } })
const whole = (text: string) => new Response(vtt(text), { status: 200 })
const status = (n: number, h: Record<string, string> = {}) => new Response('{}', { status: n, headers: h })

/** A follow run over scripted answers: Error = the network fails. Records what was shown and the pauses. */
async function run(answers: (Response | Error)[]) {
  const shown: string[][] = []
  const pauses: number[] = []
  let asked = 0
  const fetchFn = (async () => {
    asked++
    const a = answers.shift()
    if (a === undefined) throw new Error('asked more than scripted')
    if (a instanceof Error) throw a
    return a
  }) as unknown as typeof fetch
  const ac = new AbortController()
  await followSubtitles(
    'https://x/sub.vtt',
    ac.signal,
    (cues: Cue[]) => shown.push(cues.map((c) => c.text)),
    {
      fetch: fetchFn,
      wait: async (ms) => {
        pauses.push(ms)
      },
    },
  )
  return { shown, pauses, asked }
}

describe('subtitle retry policy', () => {
  it('retries server trouble, timeouts and rate limits, not a missing track', () => {
    for (const s of [500, 502, 503, 504, 408, 429]) expect(subRetryable(s)).toBe(true)
    for (const s of [400, 401, 403, 404, 410]) expect(subRetryable(s)).toBe(false)
  })
  it('backs off to 30 s', () => {
    expect([1, 2, 3, 4, 5, 6].map(subBackoffMs)).toEqual([3000, 6000, 12000, 24000, 30000, 30000])
  })
})

describe('followSubtitles', () => {
  it('asks again after a partial answer until it is whole', async () => {
    const r = await run([partial('a'), partial('b'), whole('c')])
    expect(r.shown).toEqual([['a'], ['b'], ['c']])
    expect(r.pauses).toEqual([5000, 5000])
    expect(r.asked).toBe(3)
  })

  it('goes on asking after a failed re-ask, and keeps what was shown', async () => {
    const r = await run([partial('a'), new Error('network'), status(502), partial('b'), whole('c')])
    expect(r.shown).toEqual([['a'], ['b'], ['c']]) // no empty list in between
    expect(r.pauses).toEqual([5000, 3000, 6000, 5000])
  })

  it('a good answer starts the failure count again', async () => {
    const answers: (Response | Error)[] = []
    for (let i = 0; i < SUB_MAX_FAILURES - 1; i++) answers.push(new Error('x'))
    answers.push(partial('a'))
    for (let i = 0; i < SUB_MAX_FAILURES - 1; i++) answers.push(new Error('x'))
    answers.push(whole('b'))
    const r = await run(answers)
    expect(r.shown.at(-1)).toEqual(['b'])
  })

  it('gives up after SUB_MAX_FAILURES failed asks in a row, with what was shown kept', async () => {
    const answers: (Response | Error)[] = [partial('a')]
    for (let i = 0; i < SUB_MAX_FAILURES + 3; i++) answers.push(new Error('network'))
    const r = await run(answers)
    expect(r.asked).toBe(1 + SUB_MAX_FAILURES)
    expect(r.shown).toEqual([['a']])
  })

  it('gives up at once on a missing or forbidden track', async () => {
    for (const s of [401, 403, 404, 410]) {
      const r = await run([partial('a'), status(s), whole('never')])
      expect(r.asked).toBe(2)
      expect(r.shown).toEqual([['a']])
    }
  })

  it('shows an empty track when the first ask fails for good', async () => {
    const r = await run([status(404)])
    expect(r.shown).toEqual([[]])
    expect(r.asked).toBe(1)
  })

  it('a 503 is asked again after its Retry-After, however many times', async () => {
    const answers: (Response | Error)[] = []
    for (let i = 0; i < SUB_MAX_FAILURES * 3; i++) answers.push(status(503, { 'Retry-After': '2' }))
    answers.push(whole('ready'))
    const r = await run(answers)
    expect(r.shown).toEqual([['ready']])
    expect(r.pauses.every((p) => p === 2000)).toBe(true)
  })

  it('stops when aborted, without showing anything more', async () => {
    const ac = new AbortController()
    const shown: number[] = []
    let asked = 0
    await followSubtitles('https://x/s.vtt', ac.signal, (c) => shown.push(c.length), {
      fetch: (async () => {
        asked++
        return partial('a')
      }) as unknown as typeof fetch,
      wait: async () => ac.abort(),
    })
    expect(asked).toBe(1)
    expect(shown).toEqual([1])
  })

  it('says it asks again for partial answers (X-Vault-Caps: subs-partial)', async () => {
    const inits: RequestInit[] = []
    await followSubtitles('https://x/s.vtt', new AbortController().signal, () => {}, {
      fetch: (async (_url: unknown, init: RequestInit) => {
        inits.push(init)
        return whole('a')
      }) as unknown as typeof fetch,
    })
    expect(inits).toHaveLength(1)
    expect(new Headers(inits[0]!.headers).get(CAPS_HEADER)).toBe('subs-partial')
    expect(CAPS_HEADER).toBe('X-Vault-Caps')
  })
})
