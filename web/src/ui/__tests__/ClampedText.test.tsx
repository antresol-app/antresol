// ui/ClampedText: a long text cut to its lines, «Подробнее» only when it is
// cut, the whole text in a sheet.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { ClampedText } from '../ClampedText'

afterEach(() => vi.restoreAllMocks())

/** jsdom lays nothing out: the text's box is as tall as `scroll` inside `client`. */
function layout(scroll: number, client: number) {
  vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockReturnValue(scroll)
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(client)
}

describe('ClampedText', () => {
  it('a text that fits shows whole, with no «Подробнее»', () => {
    layout(36, 36)
    render(<ClampedText text="ffmpeg: exit 1" title="Вий" />)
    expect(screen.getByText('ffmpeg: exit 1')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Подробнее' })).toBeNull()
  })

  it('a cut text has «Подробнее», which shows all of it in a sheet', async () => {
    layout(400, 36)
    const long = 'decode at 50%: '.repeat(40).trim()
    render(<ClampedText text={long} title="Серия 12" mono />)
    await userEvent.click(screen.getByRole('button', { name: 'Подробнее' }))
    const sheet = screen.getByRole('dialog', { name: 'Серия 12' })
    expect(within(sheet).getByText(long)).toBeInTheDocument()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Готово' }))
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})
