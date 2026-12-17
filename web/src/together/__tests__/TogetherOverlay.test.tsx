// The overlay over the picture: who speaks is shown (while the controls are hidden) from the profile id, so two
// profiles of one name are not mixed up; the wait shows a face and a word for each of the session; what somebody
// did is said in a neutral line («Папа: пауза»), with the face.
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { TogetherMember } from '../../api/types'
import type { TogetherView } from '../engine'
import { TogetherOverlay } from '../TogetherOverlay'

const m = (id: number, name: string, status: TogetherMember['status'] = 'joined'): TogetherMember => ({ id, name, avatar: `grad-${id}`, status })
const people = [m(1, 'Мама'), m(2, 'Саша'), m(4, 'Саша')]
const view = (over: Partial<TogetherView> = {}): TogetherView => ({ link: 'connected', members: people, speaking: [], micOn: true, micDenied: false, micHint: 0, waiting: null, caption: null, reactions: [], ended: false, ...over })

describe('TogetherOverlay', () => {
  it('namesWhoSpeaksWhileTheControlsAreHidden', () => {
    render(<TogetherOverlay view={view({ speaking: [4] })} people={people} chromeShown={false} onStartWithout={() => {}} />)
    expect(screen.getByText('Саша').closest('p')).toHaveTextContent('Саша говорит')
  })

  it('theSpeakingLineCarriesTheFaceAndTheLevelBars', () => {
    render(<TogetherOverlay view={view({ speaking: [2] })} people={people} chromeShown={false} onStartWithout={() => {}} />)
    const line = screen.getByText('Саша').closest('p')!
    expect(line).toHaveTextContent('Саша говорит')
    // the face (its initial) and four bars
    expect(line).toHaveTextContent('С')
    expect(line.querySelectorAll('[class*="level"] i')).toHaveLength(4)
  })

  it('saysNothingOfSpeakersWhileTheControlsAreOnScreen', () => {
    render(<TogetherOverlay view={view({ speaking: [4] })} people={people} chromeShown onStartWithout={() => {}} />)
    expect(screen.queryByText(/говорит/)).toBeNull()
  })

  it('theWaitShowsAFaceAndAWordForEachOfTheSession', () => {
    const members = [m(1, 'Мама'), m(2, 'Саша'), m(3, 'Папа'), m(5, 'Лиза', 'invited'), m(6, 'Костя', 'left')]
    render(<TogetherOverlay view={view({ members, waiting: { names: ['Папа', 'Лиза'], ids: [3, 5], canStartWithout: false } })} people={members} chromeShown onStartWithout={() => {}} />)
    const card = screen.getByTestId('together-wait')
    expect(within(card).getByText('Ожидаем: Папа, Лиза')).toBeInTheDocument()
    // those who left are not in it; the rest each have a word
    const faces = within(card).getAllByRole('listitem')
    expect(faces.map((f) => f.getAttribute('aria-label'))).toEqual(['Мама, на месте', 'Саша, на месте', 'Папа, загружает', 'Лиза, подключается'])
    expect(faces.map((f) => f.getAttribute('data-state'))).toEqual(['ready', 'ready', 'loading', 'joining'])
    // nobody has waited 20 s yet
    expect(within(card).queryByRole('button')).toBeNull()
  })

  it('theWaitTellsTwoProfilesOfOneNameApartById', () => {
    render(<TogetherOverlay view={view({ waiting: { names: ['Саша'], ids: [4], canStartWithout: false } })} people={people} chromeShown onStartWithout={() => {}} />)
    const faces = within(screen.getByTestId('together-wait')).getAllByRole('listitem')
    expect(faces.map((f) => f.getAttribute('data-state'))).toEqual(['ready', 'ready', 'loading'])
  })

  it('startWithoutThemAppearsWithTheOfferAndIsPressed', async () => {
    const onStart = vi.fn()
    render(<TogetherOverlay view={view({ waiting: { names: ['Саша'], ids: [2], canStartWithout: true } })} people={people} chromeShown onStartWithout={onStart} />)
    await userEvent.click(within(screen.getByTestId('together-wait')).getByRole('button', { name: 'Начать без них' }))
    expect(onStart).toHaveBeenCalledTimes(1)
  })

  it('whatSomebodyDidIsSaidNeutrallyWithTheirFace', () => {
    const caption = (kind: 'pause' | 'play' | 'seek' | 'next') => view({ caption: { key: 1, kind, name: 'Мама', by: 1 } })
    const line = (container: HTMLElement) => container.querySelector('p')!
    const { container, rerender } = render(<TogetherOverlay view={caption('pause')} people={people} chromeShown onStartWithout={() => {}} />)
    expect(line(container)).toHaveTextContent('Мама: пауза')
    // the face of the one who did it
    expect(line(container).querySelector('[class*="avatar"]')).toHaveTextContent('М')
    rerender(<TogetherOverlay view={caption('play')} people={people} chromeShown onStartWithout={() => {}} />)
    expect(line(container)).toHaveTextContent('Мама: продолжить')
    rerender(<TogetherOverlay view={caption('seek')} people={people} chromeShown onStartWithout={() => {}} />)
    expect(line(container)).toHaveTextContent('Мама: перемотка')
    rerender(<TogetherOverlay view={caption('next')} people={people} chromeShown onStartWithout={() => {}} />)
    expect(line(container)).toHaveTextContent('Мама: следующая серия')
  })

  it('aLongNameIsTheOnePartThatGivesWay: the words around it are their own pieces', () => {
    const long = 'Константин Константинопольский'
    const { container } = render(<TogetherOverlay view={view({ caption: { key: 1, kind: 'pause', name: long, by: 1 } })} people={people} chromeShown onStartWithout={() => {}} />)
    expect(screen.getByText(long)).toBeInTheDocument()
    // «: пауза» is a piece of its own, which never shrinks
    expect(screen.getByText(': пауза')).toBeInTheDocument()
    expect(container.querySelector('p')).toHaveTextContent(`${long}: пауза`)
  })

  it('theWordsMoveBelowTheRowOfReactionsWhileItIsOpen', () => {
    const { container, rerender } = render(<TogetherOverlay view={view()} people={people} chromeShown onStartWithout={() => {}} />)
    const notes = () => container.querySelector('[class*="notes"]')!
    expect(notes().hasAttribute('data-picker')).toBe(false)
    rerender(<TogetherOverlay view={view()} people={people} chromeShown pickerOpen onStartWithout={() => {}} />)
    expect(notes().hasAttribute('data-picker')).toBe(true)
  })
})
