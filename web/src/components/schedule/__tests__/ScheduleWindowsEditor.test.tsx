// The schedule windows editor: «Сразу» / «По расписанию», windows with the
// server's time zone, added and removed; the last window and the last day stay.
import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { GroupedSection } from '../../../ui/List'
import { ScheduleWindowsEditor, type ScheduleValue } from '../ScheduleWindowsEditor'

function Harness({ initial, seen }: { initial: ScheduleValue; seen: (v: ScheduleValue) => void }) {
  const [v, setV] = useState(initial)
  return (
    <GroupedSection>
      <ScheduleWindowsEditor
        label="Когда сжимать"
        value={v}
        timeZone="MSK"
        onChange={(n) => {
          seen(n)
          setV(n)
        }}
      />
    </GroupedSection>
  )
}

describe('ScheduleWindowsEditor', () => {
  it('windows with the server time zone, added and removed', async () => {
    const seen = vi.fn()
    render(<Harness initial={{ mode: 'now', windows: [] }} seen={seen} />)
    expect(screen.queryByText('Время сервера (MSK)')).toBeNull()
    await userEvent.click(screen.getByRole('radio', { name: 'По расписанию' }))
    // switching to windows makes the first one
    expect(await screen.findByText('Время сервера (MSK)')).toBeInTheDocument()
    expect(seen).toHaveBeenLastCalledWith({ mode: 'windows', windows: [{ days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '06:00' }] })
    expect(screen.getAllByRole('group', { name: /^Окно/ })).toHaveLength(1)
    // the only window cannot be removed
    expect(screen.queryByRole('button', { name: /Удалить окно/ })).toBeNull()

    await userEvent.click(screen.getByRole('button', { name: 'Добавить окно' }))
    expect(await screen.findAllByRole('group', { name: /^Окно/ })).toHaveLength(2)
    const second = screen.getByRole('group', { name: 'Окно 2' })
    fireEvent.change(within(second).getByLabelText('От'), { target: { value: '23:30' } })
    await waitFor(() => expect(seen.mock.lastCall![0].windows[1]).toMatchObject({ from: '23:30', to: '06:00' }))
    // a day goes off
    await userEvent.click(within(second).getByRole('button', { name: 'вс' }))
    await waitFor(() => expect(seen.mock.lastCall![0].windows[1].days).toEqual([1, 2, 3, 4, 5, 6]))

    await userEvent.click(screen.getByRole('button', { name: 'Удалить окно 2' }))
    await waitFor(() => expect(screen.getAllByRole('group', { name: /^Окно/ })).toHaveLength(1))
    expect(seen.mock.lastCall![0].windows).toHaveLength(1)
  })

  it('the last day of a window stays', async () => {
    const seen = vi.fn()
    render(<Harness initial={{ mode: 'windows', windows: [{ days: [3], from: '01:00', to: '06:00' }] }} seen={seen} />)
    await userEvent.click(await screen.findByRole('button', { name: 'ср' }))
    expect(seen).not.toHaveBeenCalled()
  })

  it('a missing list of windows (null from a fresh server) is an empty one', async () => {
    const seen = vi.fn()
    render(<Harness initial={{ mode: 'now', windows: null as unknown as ScheduleValue['windows'] }} seen={seen} />)
    await userEvent.click(screen.getByRole('radio', { name: 'По расписанию' }))
    expect(seen).toHaveBeenLastCalledWith({ mode: 'windows', windows: [{ days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '06:00' }] })
    expect(await screen.findAllByRole('group', { name: /^Окно/ })).toHaveLength(1)
  })

  it('«Сразу» keeps the windows for later', async () => {
    const seen = vi.fn()
    render(<Harness initial={{ mode: 'windows', windows: [{ days: [1], from: '01:00', to: '06:00' }] }} seen={seen} />)
    await userEvent.click(await screen.findByRole('radio', { name: 'Сразу' }))
    expect(seen).toHaveBeenLastCalledWith({ mode: 'now', windows: [{ days: [1], from: '01:00', to: '06:00' }] })
    expect(screen.queryByText('Время сервера (MSK)')).toBeNull()
  })
})
