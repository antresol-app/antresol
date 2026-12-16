// What a suggested file becomes: the picture's change, the heavy audio of
// the same pass, or the heavy audio alone («Тяжёлый звук»).
import { describe, expect, it } from 'vitest'
import type { OptimizeSuggestion } from '../../../api/optimize'
import { t } from '../../../i18n'
import { suggestionLine } from '../fileText'

const sg = (patch: Partial<OptimizeSuggestion> = {}): OptimizeSuggestion => ({
  fileId: 1, title: 'Дюна', show: '', season: 0, episode: 0, kind: 'video', size: 26e9, durationMs: 8_802_690, codec: 'h264',
  width: 1920, height: 1080, bitrate: 25_000_000, outHeight: 1080, outBitrate: 7_000_000, quality: 'balanced', estBytes: 10e9, ...patch,
})

describe('suggestionLine', () => {
  it('names the picture’s change', () => {
    expect(suggestionLine(sg(), t)).toBe('H.264 · 1080p · 25 Мбит/с → HEVC · Сбалансированное · 7 Мбит/с')
  })
  it('adds the heavy audio slimmed in the same pass', () => {
    expect(suggestionLine(sg({ audioSaving: 14e9 }), t)).toBe('H.264 · 1080p · 25 Мбит/с → HEVC · Сбалансированное · 7 Мбит/с · и тяжёлый звук')
  })
  it('leaves the bit rate out when the result’s is not known', () => {
    expect(suggestionLine(sg({ outBitrate: 0 }), t)).toBe('H.264 · 1080p · 25 Мбит/с → HEVC · Сбалансированное')
  })
  it('says «Тяжёлый звук» when only the audio changes', () => {
    expect(suggestionLine(sg({ codec: 'hevc', audioOnly: true, audioSaving: 14e9, outBitrate: 0, quality: '' }), t)).toBe('Тяжёлый звук · HEVC · 1080p · 25 Мбит/с')
  })
})
