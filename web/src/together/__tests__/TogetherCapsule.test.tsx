import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { TogetherMember } from '../../api/types'
import { TogetherCapsule, type TogetherCapsuleProps } from '../TogetherCapsule'

const m = (id: number, name: string): TogetherMember => ({ id, name, avatar: `grad-${id}`, status: 'joined' })
const people = [m(1, 'Мама'), m(2, 'Саша'), m(3, 'Папа')]

function capsule(over: Partial<TogetherCapsuleProps> = {}) {
  const props: TogetherCapsuleProps = { people, speaking: [], link: 'connected', micOn: true, micDenied: false, hidden: false, balance: 0.5, onBalance: vi.fn(), onMic: vi.fn(), onReact: vi.fn(), onLeave: vi.fn(), onOpenChange: vi.fn(), ...over }
  const view = render(<TogetherCapsule {...props} />)
  return { props, ...view }
}

describe('TogetherCapsule', () => {
  it('showsEveryoneInTheSessionAndRingsTheOneSpeaking', () => {
    capsule({ speaking: [2] })
    const group = screen.getByTestId('together-capsule')
    const items = group.querySelectorAll('li')
    expect(items).toHaveLength(3)
    expect([...items].map((li) => li.hasAttribute('data-speaking'))).toEqual([false, true, false])
    // the speaking one says so to a screen reader
    expect(screen.getByLabelText('Саша говорит')).toBeInTheDocument()
    expect(screen.getByLabelText('Папа')).toBeInTheDocument()
  })

  it('hidesWithThePlayersControls', () => {
    const { container, rerender, props } = capsule({ hidden: false })
    const wrap = () => container.firstElementChild!
    expect(wrap().hasAttribute('data-hidden')).toBe(false)
    rerender(<TogetherCapsule {...props} hidden />)
    expect(wrap().hasAttribute('data-hidden')).toBe(true)
  })

  it('theMicrophoneButtonSaysWhatItDoesAndCrossesOutWhenOff', async () => {
    const { rerender, props } = capsule()
    await userEvent.click(screen.getByRole('button', { name: 'Выключить микрофон' }))
    expect(props.onMic).toHaveBeenCalledTimes(1)
    rerender(<TogetherCapsule {...props} micOn={false} />)
    expect(screen.getByRole('button', { name: 'Включить микрофон' })).toBeInTheDocument()
    rerender(<TogetherCapsule {...props} micOn={false} micDenied />)
    expect(screen.getByRole('button', { name: 'Микрофон не разрешён' })).toBeInTheDocument()
  })

  it('theMicrophoneButtonIsNotAToggleSoNothingSaysItIsPressedWhileTheMicrophoneIsOff', () => {
    const { rerender, props } = capsule({ micOn: false })
    const mic = screen.getByRole('button', { name: 'Включить микрофон' })
    expect(mic).not.toHaveAttribute('aria-pressed', 'true')
    rerender(<TogetherCapsule {...props} micOn />)
    expect(screen.getByRole('button', { name: 'Выключить микрофон' })).not.toHaveAttribute('aria-pressed', 'true')
  })

  it('aLinkThatIsLostShowsAQuietNoConnectionAndTheMicrophoneWaits', async () => {
    const { rerender, props } = capsule()
    expect(screen.queryByText('Нет связи')).toBeNull()
    rerender(<TogetherCapsule {...props} link="reconnecting" />)
    expect(screen.getByRole('status')).toHaveTextContent('Нет связи')
    expect(screen.getByRole('button', { name: 'Выключить микрофон' })).toBeDisabled()
    rerender(<TogetherCapsule {...props} link="lost" />)
    expect(screen.getByRole('status')).toHaveTextContent('Нет связи')
    // joining: nothing is said of a link yet, and the microphone waits for the room all the same
    rerender(<TogetherCapsule {...props} link="connecting" />)
    expect(screen.queryByText('Нет связи')).toBeNull()
    expect(screen.getByRole('button', { name: 'Выключить микрофон' })).toBeDisabled()
    rerender(<TogetherCapsule {...props} link="connected" />)
    expect(screen.getByRole('button', { name: 'Выключить микрофон' })).toBeEnabled()
  })

  it('reactionsOpenAsARowAndSendOneThenClose', async () => {
    const { props } = capsule()
    expect(screen.queryByRole('group', { name: 'Реакции' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Реакции' }))
    expect(props.onOpenChange).toHaveBeenLastCalledWith(true)
    const row = screen.getByRole('group', { name: 'Реакции' })
    expect(row.querySelectorAll('button')).toHaveLength(5)
    await userEvent.click(screen.getByRole('button', { name: 'Реакция 😂' }))
    expect(props.onReact).toHaveBeenCalledWith('😂')
    expect(screen.queryByRole('group', { name: 'Реакции' })).toBeNull()
  })

  it('theReactionsCloseWhenTheControlsHide', async () => {
    const { rerender, props } = capsule()
    await userEvent.click(screen.getByRole('button', { name: 'Реакции' }))
    rerender(<TogetherCapsule {...props} hidden />)
    expect(screen.queryByRole('group', { name: 'Реакции' })).toBeNull()
  })

  it('leavingIsOneTap', async () => {
    const { props } = capsule()
    await userEvent.click(screen.getByRole('button', { name: 'Выйти' }))
    expect(props.onLeave).toHaveBeenCalledTimes(1)
  })
})

describe('TogetherCapsule sound', () => {
  it('theSoundButtonIsBeforeTheMicrophoneAndOpensAPanelWithTheBalanceSlider', async () => {
    const { props } = capsule({ balance: 0.5 })
    const sound = screen.getByRole('button', { name: 'Звук' })
    const mic = screen.getByRole('button', { name: 'Выключить микрофон' })
    expect(sound.compareDocumentPosition(mic) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(screen.queryByRole('slider')).toBeNull()
    await userEvent.click(sound)
    const slider = screen.getByRole('slider', { name: 'Баланс фильма и голосов' })
    expect(slider).toHaveValue('0.5')
    expect(screen.getByText('Баланс')).toBeInTheDocument()
    expect(screen.getByText('Фильм')).toBeInTheDocument()
    expect(screen.getByText('Голоса')).toBeInTheDocument()
    expect(screen.getByText('Вправо — голоса громче и фильм тише, пока говорят')).toBeInTheDocument()
    // the player keeps its controls while the panel is open
    expect(props.onOpenChange).toHaveBeenLastCalledWith(true)
    fireEvent.change(slider, { target: { value: '0.8' } })
    expect(props.onBalance).toHaveBeenCalledWith(0.8)
  })

  it('aPressOutsideClosesThePanel', async () => {
    const { props } = capsule()
    await userEvent.click(screen.getByRole('button', { name: 'Звук' }))
    expect(screen.getByRole('slider')).toBeInTheDocument()
    await userEvent.click(document.body)
    await waitFor(() => expect(screen.queryByRole('slider')).toBeNull())
    expect(props.onOpenChange).toHaveBeenLastCalledWith(false)
  })
})
