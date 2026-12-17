import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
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

  it('aGreyFaceSaysWhyInALineInsideTheSheetAndIsNotCounted', async () => {
    stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Лиза')
    const grey = screen.getByRole('button', { name: /Лиза.*нельзя/ })
    expect(grey).toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(grey)
    // the reason is a line of the sheet itself (a toast over its foot would cover the faces or the button)
    const dialog = screen.getByRole('dialog')
    const reason = await within(dialog).findByText('Позвать «Лиза» нельзя: фильм старше её возрастного ограничения')
    expect(reason).toHaveAttribute('role', 'status')
    expect(dialog).toContainElement(reason)
    expect(screen.queryByTestId('toast-region')).toBeNull()
    expect(screen.getByRole('button', { name: 'Позвать' })).toBeDisabled()
    // marking somebody who may take the line away
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Саша' }))
    expect(within(dialog).queryByText(/нельзя/)).toBeNull()
  })

  it('theMarkedFaceWearsATickAndTheFacesAreInThreeColumns', async () => {
    stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    const list = screen.getByRole('list', { name: 'Смотреть вместе' })
    expect(list.querySelectorAll('li')).toHaveLength(3)
    const cell = screen.getByRole('button', { name: 'Позвать: Саша' }).closest('li')!
    expect(cell.querySelector('[class*="tick"]')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Саша' }))
    expect(cell.querySelector('[class*="tick"]')).not.toBeNull()
    expect(cell).toHaveAttribute('data-selected')
  })

  it('peopleAlreadyInTheSessionAreNotOffered', async () => {
    stub()
    render(<InviteSheet itemId={7} exclude={[3]} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    expect(screen.queryByText('Папа')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Позвать: Папа' })).toBeNull()
    expect(screen.getByText('Лиза')).toBeInTheDocument()
  })

  it('whenEveryoneIsAlreadyHereItSaysSoInsteadOfNobodyToAsk', async () => {
    stub()
    render(<InviteSheet itemId={7} exclude={[2, 3, 4]} onInvite={async () => {}} onClose={() => {}} />)
    expect(await screen.findByText('Все, кого можно позвать, уже здесь')).toBeInTheDocument()
    expect(screen.queryByText(/Звать некого/)).toBeNull()
    expect(screen.queryByRole('list', { name: 'Смотреть вместе' })).toBeNull()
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

  it('cancelIsTheLinkInTheTopCornerAndClosesIt', async () => {
    stub()
    const onClose = vi.fn()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={onClose} />)
    await screen.findByText('Саша')
    // one «Отмена», beside the title: the foot holds the invitation alone
    const cancel = screen.getAllByRole('button', { name: 'Отмена' })
    expect(cancel).toHaveLength(1)
    const dialog = screen.getByRole('dialog')
    const foot = within(dialog).getByRole('button', { name: 'Позвать' }).parentElement!
    expect(foot).not.toContainElement(cancel[0]!)
    expect(foot.querySelectorAll('button')).toHaveLength(1)
    await userEvent.click(cancel[0]!)
    expect(onClose).toHaveBeenCalled()
  })
})
