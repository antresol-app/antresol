// The progress ring of a download card: one size and one stroke whatever the
// state — downloading, paused, failed or done (a check in place of the percent).
import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { formatPercent } from '../../i18n'
import { ProgressRing, StatusRing, type RingState } from '../StatusRing'

const geometry = (svg: SVGSVGElement) => ({
  width: svg.getAttribute('width'),
  height: svg.getAttribute('height'),
  strokes: [...svg.querySelectorAll('circle')].map((c) => c.getAttribute('stroke-width')),
  radii: [...svg.querySelectorAll('circle')].map((c) => c.getAttribute('r')),
})

describe('StatusRing', () => {
  it('has the same size and stroke in every state', () => {
    const states: [RingState, number][] = [
      ['active', 0.05],
      ['active', 0.99],
      ['paused', 0.35],
      ['error', 0],
      ['done', 1],
      ['bad', 1],
      ['off', 0],
    ]
    const shapes = states.map(([state, value]) => {
      const { container, unmount } = render(<StatusRing state={state} value={value} />)
      const g = geometry(container.querySelector('svg')!)
      unmount()
      return g
    })
    for (const s of shapes) expect(s).toEqual(shapes[0])
  })

  it('shows the percent while it runs and a check, not 100 %, when done', () => {
    const { container, rerender } = render(<StatusRing state="active" value={0.994} />)
    expect(container).toHaveTextContent('99%')
    expect(container.querySelector('[data-icon="check"]')).toBeNull()
    rerender(<StatusRing state="done" value={1} />)
    expect(container).not.toHaveTextContent('%')
    expect(container.querySelector('[data-icon="check"]')).not.toBeNull()
  })

  it('a failed download shows «!», not a 0 % that looks like one waiting', () => {
    const { container } = render(<StatusRing state="error" value={0} />)
    expect(container).toHaveTextContent('!')
    expect(container).not.toHaveTextContent('%')
  })

  it('the arc covers the value: 99 % leaves a gap, done closes it', () => {
    const { container, rerender } = render(<StatusRing state="active" value={0.99} />)
    const arc = () => container.querySelector('[data-arc]')!
    expect(arc().getAttribute('stroke-dasharray')).toBe('99 1')
    rerender(<StatusRing state="done" value={0.5} />)
    expect(arc().getAttribute('stroke-dasharray')).toBe('100 0')
  })

  it('a broken thing shows «!» in the red, one not set up a dash, neither a percent', () => {
    const { container, rerender } = render(<StatusRing state="bad" value={1} />)
    expect(container).toHaveTextContent('!')
    expect(container).not.toHaveTextContent('%')
    expect(container.querySelector('[data-state="bad"]')).not.toBeNull()
    rerender(<StatusRing state="off" value={0} />)
    expect(container).toHaveTextContent('–')
    expect(container).not.toHaveTextContent('%')
    expect(container.querySelector('[data-state="off"]')).not.toBeNull()
  })

  it('the check scales with a smaller ring', () => {
    const { container, rerender } = render(<StatusRing state="done" value={1} />)
    const side = () => container.querySelector('[data-icon="check"]')!.closest('svg')!.getAttribute('width')
    const big = side()
    rerender(<StatusRing state="done" value={1} size={24} />)
    expect(Number(side())).toBeLessThan(Number(big))
  })
})

describe('ProgressRing', () => {
  const arc = (c: HTMLElement) => c.querySelector('[data-arc]')!
  const track = (c: HTMLElement) => c.querySelector('circle:not([data-arc])')!

  it('is a progressbar named by its label, with the percent as its value', () => {
    render(<ProgressRing diameter={36} mode="active" pct={64} label="Прогресс" />)
    const bar = screen.getByRole('progressbar', { name: 'Прогресс' })
    expect(bar).toHaveAttribute('aria-valuemin', '0')
    expect(bar).toHaveAttribute('aria-valuemax', '100')
    expect(bar).toHaveAttribute('aria-valuenow', '64')
    expect(bar).toHaveAttribute('aria-valuetext', formatPercent(64))
  })

  it('keeps the 2 px stroke and the hairline track unless asked', () => {
    const { container } = render(<ProgressRing diameter={36} mode="active" pct={50} label="x" />)
    expect(arc(container).getAttribute('stroke-width')).toBe('2')
    expect(track(container).getAttribute('stroke-width')).toBe('2')
    expect(container.querySelector('[data-track]')).toBeNull()
  })

  it('takes a stroke and a visible track, the ring staying inside its diameter', () => {
    const { container } = render(<ProgressRing diameter={24} mode="active" pct={50} label="x" stroke={2.4} track="fill" />)
    expect(arc(container).getAttribute('stroke-width')).toBe('2.4')
    expect(track(container).getAttribute('stroke-width')).toBe('2.4')
    expect(container.querySelector('[data-track="fill"]')).not.toBeNull()
    // outer edge = centre radius + half the stroke = half the diameter
    expect(Number(arc(container).getAttribute('r')) + 1.2).toBeCloseTo(12)
  })

  it('draws no dot at 0 %, and a closed ring at 100 %', () => {
    const { container, rerender } = render(<ProgressRing diameter={24} mode="active" pct={0} label="x" />)
    expect(arc(container).getAttribute('stroke-dasharray')).toBe('0 100')
    expect(arc(container)).toHaveAttribute('data-empty')
    rerender(<ProgressRing diameter={24} mode="active" pct={100} label="x" />)
    expect(arc(container).getAttribute('stroke-dasharray')).toBe('100 0')
    expect(arc(container)).not.toHaveAttribute('data-empty')
  })
})
