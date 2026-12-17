// The room's data channel: the JSON every platform sends and reads.
import { describe, expect, it } from 'vitest'
import type { TogetherState } from '../../api/types'
import { REACTIONS, REACTION_MS, decodeMessage, encodeMessage, type TogetherMessage } from '../protocol'

const state: TogetherState = { itemId: 7, position: 61.25, rate: 1, playing: true, atMs: 1_700_000_000_123, by: 2, seq: 9 }
const json = (m: TogetherMessage) => JSON.parse(encodeMessage(m)) as Record<string, unknown>
const keys = (o: object) => Object.keys(o).sort()

describe('protocol', () => {
  it('stateIsWrittenWithTheKindInTAndTheStateInS', () => {
    const obj = json({ t: 'state', s: state })
    expect(keys(obj)).toEqual(['s', 't'])
    expect(obj.t).toBe('state')
    const s = obj.s as Record<string, unknown>
    expect(keys(s)).toEqual(['atMs', 'by', 'itemId', 'playing', 'position', 'rate', 'seq'])
    expect(s).toEqual({ itemId: 7, position: 61.25, rate: 1, playing: true, atMs: 1_700_000_000_123, by: 2, seq: 9 })
  })

  it('reactWaitAndHelloAreWrittenWithTheirFields', () => {
    const react = json({ t: 'react', e: REACTIONS[1]!, by: 3 })
    expect(keys(react)).toEqual(['by', 'e', 't'])
    expect(react).toEqual({ t: 'react', e: REACTIONS[1], by: 3 })

    const wait = json({ t: 'wait', by: 4, waiting: true })
    expect(keys(wait)).toEqual(['by', 't', 'waiting'])
    expect(wait.t).toBe('wait')
    expect(wait.waiting).toBe(true)

    expect(json({ t: 'hello' })).toEqual({ t: 'hello' })
  })

  it('aStateTheServerHoldsIsMarkedAndReadsBackMarked', () => {
    const marked: TogetherMessage = { t: 'state', s: state, server: true }
    expect(json(marked)).toEqual({ t: 'state', s: state, server: true })
    expect(decodeMessage(encodeMessage(marked))).toEqual(marked)
    // an unmarked state stays unmarked; the field is only ever the literal true
    expect(keys(json({ t: 'state', s: state }))).toEqual(['s', 't'])
    expect(decodeMessage(JSON.stringify({ t: 'state', s: state, server: false }))).toEqual({ t: 'state', s: state })
    expect(decodeMessage(JSON.stringify({ t: 'state', s: state, server: 'yes' }))).toEqual({ t: 'state', s: state })
  })

  it('everyMessageReadsBackAsItWasWritten', () => {
    const messages: TogetherMessage[] = [
      { t: 'state', s: state },
      { t: 'state', s: { itemId: 0, position: 0, rate: 1, playing: false, atMs: 0, by: 0, seq: 0 } },
      { t: 'react', e: REACTIONS[0]!, by: 1 },
      { t: 'wait', by: 5, waiting: false },
      { t: 'hello' },
    ]
    for (const m of messages) {
      expect(decodeMessage(encodeMessage(m))).toEqual(m)
      expect(decodeMessage(new TextEncoder().encode(encodeMessage(m)))).toEqual(m)
    }
  })

  it('aMessageFromAnotherPlatformReads', () => {
    const text = '{"t":"state","s":{"itemId":12,"position":3.5,"rate":1,"playing":false,"atMs":1700000000000,"by":4,"seq":2}}'
    expect(decodeMessage(text)).toEqual({ t: 'state', s: { itemId: 12, position: 3.5, rate: 1, playing: false, atMs: 1_700_000_000_000, by: 4, seq: 2 } })
    expect(decodeMessage('{"t":"hello"}')).toEqual({ t: 'hello' })
    expect(decodeMessage('{"waiting":true,"by":2,"t":"wait"}')).toEqual({ t: 'wait', by: 2, waiting: true })
  })

  it('fieldsAMessageDoesNotKnowAreIgnored', () => {
    expect(decodeMessage('{"t":"hello","v":2}')).toEqual({ t: 'hello' })
    expect(decodeMessage(`{"t":"react","e":"${REACTIONS[4]}","by":6,"extra":[1]}`)).toEqual({ t: 'react', e: REACTIONS[4], by: 6 })
  })

  it('aStateMissingFieldsReadsWithTheirDefaults', () => {
    expect(decodeMessage('{"t":"state","s":{"seq":1}}')).toEqual({ t: 'state', s: { itemId: 0, position: 0, rate: 1, playing: false, atMs: 0, by: 0, seq: 1 } })
  })

  it('whatIsNotOurMessageReadsAsNull', () => {
    expect(decodeMessage('')).toBeNull()
    expect(decodeMessage('not json')).toBeNull()
    expect(decodeMessage('[1,2]')).toBeNull()
    expect(decodeMessage('{"t":"newkind","x":1}')).toBeNull()
    expect(decodeMessage('{"s":{"seq":1}}')).toBeNull()
    expect(decodeMessage('{"t":"state"}')).toBeNull()
    expect(decodeMessage('{"t":"react","by":1}')).toBeNull()
    expect(decodeMessage('{"t":"wait","by":"x","waiting":true}')).toBeNull()
    expect(decodeMessage(new Uint8Array([0xc3, 0x28]))).toBeNull()
  })

  it('aReactionOutsideTheFiveReadsAsNull', () => {
    expect(decodeMessage('{"t":"react","e":"🔥","by":1}')).toBeNull()
    expect(decodeMessage('{"t":"react","e":"","by":1}')).toBeNull()
    // The heart without its variation selector is another string.
    expect(decodeMessage('{"t":"react","e":"❤","by":1}')).toBeNull()
  })

  it('theFiveReactionsAreExactlyThese', () => {
    expect([...REACTIONS]).toEqual([[0x2764, 0xfe0f], [0x1f602], [0x1f62e], [0x1f622], [0x1f44f]].map((cp) => String.fromCodePoint(...cp)))
    expect(REACTION_MS).toBe(2_000)
  })
})
