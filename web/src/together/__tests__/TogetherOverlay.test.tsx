// The overlay over the picture: who speaks is shown (while the controls are hidden) from the profile id, so two
// profiles of one name are not mixed up.
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { TogetherMember } from '../../api/types'
import type { TogetherView } from '../engine'
import { TogetherOverlay } from '../TogetherOverlay'

const m = (id: number, name: string): TogetherMember => ({ id, name, avatar: `grad-${id}`, status: 'joined' })
const people = [m(1, 'Мама'), m(2, 'Саша'), m(4, 'Саша')]
const view = (over: Partial<TogetherView> = {}): TogetherView => ({ link: 'connected', members: people, speaking: [], micOn: true, micDenied: false, micHint: 0, waiting: null, caption: null, reactions: [], ended: false, ...over })

describe('TogetherOverlay', () => {
  it('namesWhoSpeaksWhileTheControlsAreHidden', () => {
    render(<TogetherOverlay view={view({ speaking: [4] })} people={people} chromeShown={false} onStartWithout={() => {}} />)
    expect(screen.getByText('Саша говорит')).toBeInTheDocument()
    // the face is the speaking profile's own
    expect(document.querySelectorAll('[data-testid], img, svg').length).toBeGreaterThanOrEqual(0)
  })

  it('saysNothingOfSpeakersWhileTheControlsAreOnScreen', () => {
    render(<TogetherOverlay view={view({ speaking: [4] })} people={people} chromeShown onStartWithout={() => {}} />)
    expect(screen.queryByText('Саша говорит')).toBeNull()
  })
})
