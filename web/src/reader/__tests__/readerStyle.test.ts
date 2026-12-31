import { describe, expect, it } from 'vitest'
import { DEFAULT_PREFS } from '../prefs'
import { bookCss } from '../readerStyle'

describe('bookCss', () => {
  it('keeps the web look by default', () => {
    const css = bookCss(DEFAULT_PREFS)
    expect(css).toContain('line-height: 1.5')
    expect(css).toContain('text-align: justify')
    expect(css).not.toContain('font-weight: 600')
    expect(bookCss(DEFAULT_PREFS, true)).toContain('text-align: start')
  })

  it('applies line spacing, bold and justification', () => {
    const css = bookCss({ ...DEFAULT_PREFS, lineSpacing: 'loose', bold: true, justify: false })
    expect(css).toContain('line-height: 1.75')
    expect(css).toContain('font-weight: 600')
    expect(css).toContain('text-align: start')
    expect(bookCss({ ...DEFAULT_PREFS, justify: true }, true)).toContain('text-align: justify')
  })

  // an SVG page of the spine is its own document: its root is the drawing
  it('gives an SVG page light paper in a dark theme only, and leaves its size alone', () => {
    expect(bookCss({ ...DEFAULT_PREFS, theme: 'night' })).toContain('svg:root { background: #d1d1d6 !important; }')
    expect(bookCss({ ...DEFAULT_PREFS, theme: 'quiet' })).toContain('svg:root { background: #d4d4d6 !important; }')
    for (const theme of ['original', 'paper'] as const) expect(bookCss({ ...DEFAULT_PREFS, theme })).not.toContain('svg:root')
    // pictures inside a chapter shrink to it; the page that is one is fitted by the paginator
    expect(bookCss(DEFAULT_PREFS)).toContain('img, html svg { max-width: 100%; height: auto; }')
  })

  it('the Books themes: quiet is dark, bold is bold, focus is serif', () => {
    const quiet = bookCss({ ...DEFAULT_PREFS, theme: 'quiet' })
    expect(quiet).toContain('color-scheme: dark')
    expect(quiet).toContain('#4a4a4d')
    expect(bookCss({ ...DEFAULT_PREFS, theme: 'bold' })).toContain('font-weight: 600')
    expect(bookCss({ ...DEFAULT_PREFS, theme: 'focus' })).toContain('Iowan Old Style')
    expect(bookCss({ ...DEFAULT_PREFS, theme: 'focus', font: 'georgia' })).not.toContain('Iowan Old Style')
    expect(bookCss({ ...DEFAULT_PREFS, theme: 'calm' })).toContain('#ede0c8')
  })
})
