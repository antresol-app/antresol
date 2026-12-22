import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { TogetherPerson } from '../../api/types'
import { setLanguagePref } from '../../i18n'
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

  it('opensWithNobodyMarkedAndTheButtonWaitsForSomebody', async () => {
    stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    for (const name of ['Позвать: Саша', 'Позвать: Папа']) expect(screen.getByRole('button', { name })).toHaveAttribute('aria-pressed', 'false')
    const dialog = screen.getByRole('dialog')
    expect(dialog.querySelectorAll('[aria-pressed="true"]')).toHaveLength(0)
    expect(dialog.querySelector('[data-selected]')).toBeNull()
    const cta = screen.getByRole('button', { name: 'Позвать' })
    expect(cta).toBeDisabled()
    expect(cta).toHaveTextContent(/^Позвать$/)
  })

  it('theButtonCountsFromOneAndIsDisabledAgainWhenTheLastMarkGoes', async () => {
    stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Саша' }))
    expect(screen.getByRole('button', { name: 'Позвать (1)' })).toBeEnabled()
    await userEvent.click(screen.getByRole('button', { name: 'Позвать: Саша' }))
    const cta = screen.getByRole('button', { name: 'Позвать' })
    expect(cta).toBeDisabled()
    expect(cta).toHaveTextContent(/^Позвать$/)
  })

  it('theEnglishButtonReadsInviteAndCountsTheSameWay', async () => {
    setLanguagePref('en')
    stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    expect(screen.getByRole('button', { name: 'Invite' })).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'Invite Саша' }))
    expect(screen.getByRole('button', { name: 'Invite (1)' })).toBeEnabled()
    await userEvent.click(screen.getByRole('button', { name: 'Invite Саша' }))
    expect(screen.getByRole('button', { name: 'Invite' })).toBeDisabled()
  })

  it('namesTheEpisodeAndWhereItGoesOnFromUnderTheTitle', async () => {
    stub()
    render(<InviteSheet itemId={7} itemLine="С1, Э5 · Хорошая жизнь · Миллиарды" position={307} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    const dialog = screen.getByRole('dialog')
    const line = within(dialog).getByText('С1, Э5 · Хорошая жизнь · Миллиарды')
    const from = within(dialog).getByText('с 5:07')
    // the line, then the place, both before the faces
    const faces = within(dialog).getByRole('list', { name: 'Смотреть вместе' })
    expect(line.compareDocumentPosition(from) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(from.compareDocumentPosition(faces) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('theEnglishPlaceReadsFromWithTheHoursWhenThereAreAny', async () => {
    setLanguagePref('en')
    stub()
    render(<InviteSheet itemId={7} itemLine="S1, E5 · The Good Life · Billions" position={3725} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    expect(screen.getByText('from 1:02:05')).toBeInTheDocument()
  })

  it('leavesOutWhatItDoesNotKnow', async () => {
    stub()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    expect(screen.queryByText(/^с \d/)).toBeNull()
    // a title from its start has no place worth naming
    cleanup()
    render(<InviteSheet itemId={7} itemLine="Фильм" position={0} onInvite={async () => {}} onClose={() => {}} />)
    await screen.findByText('Саша')
    expect(screen.getByText('Фильм')).toBeInTheDocument()
    expect(screen.queryByText(/^с \d/)).toBeNull()
  })

  it('theFacesAreOneFixedWidthTileEachInCentredWrappingRows', () => {
    // jsdom lays nothing out: the stylesheet itself is what the spec is held to
    const css = readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../InviteSheet.module.css'), 'utf8')
    const rule = (sel: string) => new RegExp(`(?:^|\\n)${sel.replace('.', '\\.')}\\s*\\{([^}]*)\\}`).exec(css)?.[1] ?? ''
    const row = rule('.row')
    expect(row).toMatch(/display:\s*flex/)
    expect(row).toMatch(/flex-wrap:\s*wrap/)
    expect(row).toMatch(/justify-content:\s*center/)
    expect(row).not.toMatch(/grid/)
    const cell = rule('.cell')
    expect(cell).toMatch(/width:/)
    expect(cell).toMatch(/flex:\s*none/)
    // a name is one centred line with an ellipsis at its end
    const name = rule('.name')
    expect(name).toMatch(/white-space:\s*nowrap/)
    expect(name).toMatch(/text-overflow:\s*ellipsis/)
    expect(name).toMatch(/text-align:\s*center/)
    expect(name).not.toMatch(/line-clamp/)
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
    expect(screen.queryByText(/больше никого нет/)).toBeNull()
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
    expect(await screen.findByText(/больше никого нет/)).toBeInTheDocument()
  })

  it('theRoundCrossInTheTopCornerClosesItAndTheFootHoldsTheInvitationAlone', async () => {
    stub()
    const onClose = vi.fn()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={onClose} />)
    await screen.findByText('Саша')
    // no «Отмена»: the title is centred with the round ✕ in the corner, and the foot holds the invitation alone
    expect(screen.queryByRole('button', { name: 'Отмена' })).toBeNull()
    const dialog = screen.getByRole('dialog')
    const cross = within(dialog).getByRole('button', { name: 'Закрыть' })
    const foot = within(dialog).getByRole('button', { name: 'Позвать' }).parentElement!
    expect(foot).not.toContainElement(cross)
    expect(foot.querySelectorAll('button')).toHaveLength(1)
    await userEvent.click(cross)
    expect(onClose).toHaveBeenCalled()
  })

  it('escClosesIt', async () => {
    stub()
    const onClose = vi.fn()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={onClose} />)
    await screen.findByText('Саша')
    await userEvent.keyboard('{Escape}')
    expect(onClose).toHaveBeenCalled()
  })

  it('aTapOnTheDimmedAreaClosesIt', async () => {
    stub()
    const onClose = vi.fn()
    render(<InviteSheet itemId={7} onInvite={async () => {}} onClose={onClose} />)
    await screen.findByText('Саша')
    await userEvent.click(screen.getByRole('dialog').parentElement!)
    expect(onClose).toHaveBeenCalled()
  })
})
