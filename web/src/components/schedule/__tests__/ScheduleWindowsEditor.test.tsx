// The schedule windows editor: «Когда никто не смотрит» / «Только в заданные
// часы» (a pop-up on the row's line: its button says the short word, its menu
// the sentence under it), windows with the server's time zone, added and
// removed; the last window and the last day stay.
import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { GroupedSection } from '../../../ui/List'
import { ScheduleWindowsEditor, type InheritableSchedule, type ScheduleValue, type ServerZone } from '../ScheduleWindowsEditor'

const LABEL = 'Тяжёлые задачи старой медиатеки'

/** Opens the pop-up named `setting`, now showing `now`, and picks the option whose name starts with `option`. */
async function pick(setting: string, now: string, option: string) {
  await userEvent.click(screen.getByRole('button', { name: `${setting}: ${now}` }))
  await userEvent.click(await screen.findByRole('menuitemradio', { name: new RegExp(`^${option}`) }))
}

function Harness({ initial, seen, zone = { timeZone: 'Europe/Moscow', utcOffset: 'UTC+3' } }: { initial: ScheduleValue; seen: (v: ScheduleValue) => void; zone?: ServerZone }) {
  const [v, setV] = useState(initial)
  return (
    <GroupedSection>
      <ScheduleWindowsEditor
        label={LABEL}
        value={v}
        zone={zone}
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
    expect(screen.queryByText('Время сервера (Europe/Moscow, UTC+3)')).toBeNull()
    await pick(LABEL, 'Когда не смотрят', 'По часам')
    // switching to windows makes the first one
    expect(await screen.findByText('Время сервера (Europe/Moscow, UTC+3)')).toBeInTheDocument()
    expect(seen).toHaveBeenLastCalledWith({ mode: 'windows', windows: [{ days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '07:00' }] })
    expect(screen.getAllByRole('group', { name: /^Окно/ })).toHaveLength(1)
    // the only window cannot be removed
    expect(screen.queryByRole('button', { name: /Удалить окно/ })).toBeNull()

    await userEvent.click(screen.getByRole('button', { name: 'Добавить окно' }))
    expect(await screen.findAllByRole('group', { name: /^Окно/ })).toHaveLength(2)
    const second = screen.getByRole('group', { name: 'Окно 2' })
    fireEvent.change(within(second).getByLabelText('От'), { target: { value: '23:30' } })
    await waitFor(() => expect(seen.mock.lastCall![0].windows[1]).toMatchObject({ from: '23:30', to: '07:00' }))
    // a day goes on, another one, and off again
    await userEvent.click(within(second).getByRole('button', { name: 'вс' }))
    await userEvent.click(within(second).getByRole('button', { name: 'пн' }))
    await waitFor(() => expect(seen.mock.lastCall![0].windows[1].days).toEqual([0, 1]))
    await userEvent.click(within(second).getByRole('button', { name: 'вс' }))
    await waitFor(() => expect(seen.mock.lastCall![0].windows[1].days).toEqual([1]))

    await userEvent.click(screen.getByRole('button', { name: 'Удалить окно 2' }))
    await waitFor(() => expect(screen.getAllByRole('group', { name: /^Окно/ })).toHaveLength(1))
    expect(seen.mock.lastCall![0].windows).toHaveLength(1)
  })

  it('adds a window with no day chosen, which says it is not saved yet', async () => {
    const night = { days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '07:00' }
    const seen = vi.fn()
    render(<Harness initial={{ mode: 'windows', windows: [night] }} seen={seen} />)
    const hint = 'Выберите дни: без них окно не сохранится.'
    expect(screen.queryByText(hint)).toBeNull()
    const add = screen.getByRole('button', { name: 'Добавить окно' })
    await userEvent.click(add)
    expect(seen).toHaveBeenLastCalledWith({ mode: 'windows', windows: [night, { ...night, days: [] }] })
    const second = screen.getByRole('group', { name: 'Окно 2' })
    for (const day of within(second).getAllByRole('button', { pressed: false })) expect(day).toHaveAttribute('aria-pressed', 'false')
    expect(within(second).queryAllByRole('button', { pressed: true })).toHaveLength(0)
    expect(within(second).getByText(hint)).toBeInTheDocument()
    // one unfinished window at a time, and the only finished one stays
    expect(add).toBeDisabled()
    // its button keeps its place, so that the rows' times stay in line
    expect(screen.getByRole('button', { name: 'Удалить окно 1' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Удалить окно 2' })).toBeEnabled()

    await userEvent.click(within(second).getByRole('button', { name: 'сб' }))
    expect(screen.queryByText(hint)).toBeNull()
    expect(add).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Удалить окно 1' })).toBeEnabled()
  })

  it('the pop-up’s button says the short word, its menu spells each choice out under it', async () => {
    render(<Harness initial={{ mode: 'now', windows: [] }} seen={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: `${LABEL}: Когда не смотрят` }))
    const now = await screen.findByRole('menuitemradio', { name: /^Когда не смотрят/ })
    expect(now).toHaveAttribute('aria-checked', 'true')
    expect(now).toHaveTextContent('Когда никто не смотрит')
    expect(screen.getByRole('menuitemradio', { name: /^По часам/ })).toHaveTextContent('Только в заданные часы')
    expect(screen.getAllByRole('menuitemradio')).toHaveLength(2)
  })

  it('names the offset alone when the server knows no zone name', () => {
    render(<Harness initial={{ mode: 'windows', windows: [{ days: [1], from: '01:00', to: '07:00' }] }} seen={vi.fn()} zone={{ timeZone: '', utcOffset: 'UTC+3' }} />)
    expect(screen.getByText('Время сервера (UTC+3)')).toBeInTheDocument()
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
    await pick(LABEL, 'Когда не смотрят', 'По часам')
    expect(seen).toHaveBeenLastCalledWith({ mode: 'windows', windows: [{ days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '07:00' }] })
    expect(await screen.findAllByRole('group', { name: /^Окно/ })).toHaveLength(1)
  })

  it('«Когда никто не смотрит» keeps the windows for later', async () => {
    const seen = vi.fn()
    render(<Harness initial={{ mode: 'windows', windows: [{ days: [1], from: '01:00', to: '06:00' }] }} seen={seen} />)
    await pick(LABEL, 'По часам', 'Когда не смотрят')
    expect(seen).toHaveBeenLastCalledWith({ mode: 'now', windows: [{ days: [1], from: '01:00', to: '06:00' }] })
    expect(screen.queryByText('Время сервера (Europe/Moscow, UTC+3)')).toBeNull()
  })

  describe('a setting that can leave the hours to another one', () => {
    function Inheriting({ initial, seen }: { initial: InheritableSchedule; seen: (v: InheritableSchedule) => void }) {
      const [v, setV] = useState(initial)
      return (
        <GroupedSection>
          <ScheduleWindowsEditor
            label="Сжатие"
            value={v}
            zone={{ timeZone: 'Europe/Moscow', utcOffset: 'UTC+3' }}
            names={{ now: { label: 'Пока никто не смотрит' }, windows: { label: 'По расписанию' } }}
            inherit={{ label: 'Как у тяжёлых задач', short: 'Как у тяжёлых' }}
            onChange={(n) => {
              seen(n)
              setV(n)
            }}
          />
        </GroupedSection>
      )
    }
    const night = { days: [1], from: '01:00', to: '06:00' }

    it('has a third choice and names the first two as the setting does', async () => {
      render(<Inheriting initial={{ mode: 'inherit', windows: [] }} seen={vi.fn()} />)
      await userEvent.click(screen.getByRole('button', { name: 'Сжатие: Как у тяжёлых' }))
      expect(screen.getAllByRole('menuitemradio')).toHaveLength(3)
      expect(screen.getByRole('menuitemradio', { name: /^Как у тяжёлых/ })).toHaveAttribute('aria-checked', 'true')
      expect(screen.getByRole('menuitemradio', { name: /^Как у тяжёлых/ })).toHaveTextContent('Как у тяжёлых задач')
      expect(screen.getByRole('menuitemradio', { name: /^Пока никто не смотрит/ })).toHaveAttribute('aria-checked', 'false')
      expect(screen.queryByText('Только в заданные часы')).toBeNull()
      expect(screen.queryByText(/Время сервера/)).toBeNull()
    })

    it('«inherit» keeps the windows for the way back, and the way back has them', async () => {
      const seen = vi.fn()
      render(<Inheriting initial={{ mode: 'windows', windows: [night] }} seen={seen} />)
      expect(await screen.findAllByRole('group', { name: /^Окно/ })).toHaveLength(1)
      await pick('Сжатие', 'По расписанию', 'Как у тяжёлых')
      expect(seen).toHaveBeenLastCalledWith({ mode: 'inherit', windows: [night] })
      expect(screen.queryByText(/Время сервера/)).toBeNull()
      await pick('Сжатие', 'Как у тяжёлых', 'По расписанию')
      expect(seen).toHaveBeenLastCalledWith({ mode: 'windows', windows: [night] })
      expect(await screen.findAllByRole('group', { name: /^Окно/ })).toHaveLength(1)
    })

    it('a switch from «inherit» to the hours makes the first window when there is none', async () => {
      const seen = vi.fn()
      render(<Inheriting initial={{ mode: 'inherit', windows: [] }} seen={seen} />)
      await pick('Сжатие', 'Как у тяжёлых', 'По расписанию')
      expect(seen).toHaveBeenLastCalledWith({ mode: 'windows', windows: [{ days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '07:00' }] })
    })
  })
})
