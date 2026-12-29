import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { LoadFailed } from '../LoadFailed'

describe('LoadFailed', () => {
  it('says what failed, with the server’s words, and retries', async () => {
    const retry = vi.fn()
    render(<LoadFailed title="Не удалось загрузить" message="Сервер недоступен" retry="Повторить" onRetry={retry} />)
    const alert = screen.getByRole('alert')
    expect(alert).toHaveTextContent('Не удалось загрузить')
    expect(alert).toHaveTextContent('Сервер недоступен')
    expect(screen.getByRole('heading', { name: 'Не удалось загрузить' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Повторить' }))
    expect(retry).toHaveBeenCalledOnce()
  })
})

describe('LoadFailed when the connection comes back', () => {
  it('tries again by itself, once per return, and no more after it is gone', () => {
    const retry = vi.fn()
    const view = render(<LoadFailed title="Не удалось загрузить" retry="Повторить" onRetry={retry} />)
    expect(retry).not.toHaveBeenCalled()
    window.dispatchEvent(new Event('online'))
    expect(retry).toHaveBeenCalledOnce()
    view.unmount()
    window.dispatchEvent(new Event('online'))
    expect(retry).toHaveBeenCalledOnce()
  })
})
