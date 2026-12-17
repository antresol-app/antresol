import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { TogetherPerson } from '../../api/types'
import { InviteSheet } from '../InviteSheet'
import { json } from './fakes'

const person = (id: number, name: string, over: Partial<TogetherPerson> = {}): TogetherPerson => ({ id, name, avatar: `grad-${id}`, isKid: false, ok: true, ...over })
const people = [person(2, 'Саша'), person(3, 'Папа'), person(4, 'Лиза', { isKid: true, ok: false, reason: 'фильм старше её возрастного ограничения' })]

function stub(list: TogetherPerson[] | Response = people) {
  const fetchMock = vi.fn(async () => (list instanceof Response ? list : json(list)))
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

describe('InviteSheet', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('asksTheServerWhoMayWatchTheTitleAndShowsEveryone', async () => {
    const fetchMock = stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    expect(await screen.findByText('Саша')).toBeInTheDocument()
    expect(screen.getByText('Папа')).toBeInTheDocument()
    expect(screen.getByText('Лиза')).toBeInTheDocument()
    expect(String((fetchMock.mock.calls as unknown[][])[0]![0])).toContain('/api/me/together/people?item=7')
  })

  it('countsTheMarkedOnTheButton', async () => {
    stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    const cta = () => screen.getByRole('button', { name: /^Позвать( \(\d+\))?$/ })
    expect(cta()).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Саша' }))
    expect(cta()).toHaveTextContent('Позвать (1)')
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Папа' }))
    expect(screen.getByRole('button', { name: 'Позвать (2)' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Позвать: Папа' })).toHaveAttribute('aria-pressed', 'true')
    // a second tap takes the mark off
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Папа' }))
    expect(screen.getByRole('button', { name: 'Позвать (1)' })).toBeInTheDocument()
  })

  it('aGreyFaceSaysWhyInAToastAndIsNotCounted', async () => {
    stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Лиза')
    const grey = screen.getByRole('button', { name: /Лиза.*нельзя/ })
    expect(grey).toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(grey)
    expect(await screen.findByText('Позвать «Лиза» нельзя: фильм старше её возрастного ограничения')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Позвать' })).toBeDisabled()
  })

  it('invitesTheMarkedAndSaysWhenItFails', async () => {
    stub()
    const onInvite = vi.fn().mockRejectedValueOnce(new Error('network')).mockResolvedValue(undefined)
    render(<InviteSheet itemId={7} onInvite={onInvite} onClose={() => {}} />)
    await screen.findByText('Саша')
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Саша' }))
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Папа' }))
    await userEvent.click(screen.getByRole('button', { name: 'Позвать (2)' }))
    expect(onInvite).toHaveBeenCalledWith([2, 3])
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    // the marks stay: another try is one tap
    await userEvent.click(screen.getByRole('button', { name: 'Позвать (2)' }))
    await waitFor(() => expect(onInvite).toHaveBeenCalledTimes(2))
  })

  it('saysSoWhenTheListCannotBeLoaded', async () => {
    stub(json({ error: 'boom' }, 500))
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    expect(await screen.findByRole('alert')).toBeInTheDocument()
  })

  it('saysSoWhenThereIsNobodyToAsk', async () => {
    stub([])
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    expect(await screen.findByText(/Звать некого/)).toBeInTheDocument()
  })

  it('cancelClosesIt', async () => {
    stub()
    const onClose = vi.fn()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={onClose} />)
    await screen.findByText('Саша')
    await userEvent.click(screen.getByRole('button', { name: 'Отмена' }))
    expect(onClose).toHaveBeenCalled()
  })
})
