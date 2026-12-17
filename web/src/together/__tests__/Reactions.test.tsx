import { render } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { FloatingReaction } from '../engine'
import { Reactions } from '../Reactions'

const r = (key: number, emoji: FloatingReaction['emoji']): FloatingReaction => ({ key, emoji, name: 'Мама' })

describe('Reactions', () => {
  it('standsAsAColumnInTheOrderTheyCameTheNewestLast', () => {
    const { getByTestId } = render(<Reactions reactions={[r(1, '❤️'), r(2, '😂'), r(3, '😮')]} />)
    expect([...getByTestId('together-reactions').children].map((c) => c.textContent)).toEqual(['❤️', '😂', '😮'])
  })

  it('showsOnlyTheLastFewSoTheyNeverPileUpOverThePicture', () => {
    const many = [1, 2, 3, 4, 5, 6].map((k) => r(k, '👏'))
    const { getByTestId } = render(<Reactions reactions={many} />)
    expect(getByTestId('together-reactions').children).toHaveLength(4)
  })

  it('isNothingToAScreenReaderAndTakesNoPress', () => {
    const { getByTestId } = render(<Reactions reactions={[r(1, '❤️')]} />)
    expect(getByTestId('together-reactions')).toHaveAttribute('aria-hidden', 'true')
  })
})
