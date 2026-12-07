// A tile's label (ActionTiles on a phone) wraps only at its spaces: a hyphen
// («Voice-Over») is a non-breaking one, the accessible name keeps the plain text.
import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { IconButton } from '../IconButton'

describe('IconButton tile label', () => {
  it('never breaks at a hyphen', () => {
    const { container } = render(<IconButton icon="plus" label="Find Voice-Over" tile />)
    expect(container.querySelector('[data-tile-label]')?.textContent).toBe('Find Voice‑Over')
    expect(screen.getByRole('button', { name: 'Find Voice-Over' })).toBeInTheDocument()
  })

  it('a shorter tile text is treated the same', () => {
    const { container } = render(<IconButton icon="plus" label="Добавить сезон…" tile="Ну-ка" />)
    expect(container.querySelector('[data-tile-label]')?.textContent).toBe('Ну‑ка')
  })
})
