// «Сжать…»: the sheet asks the estimate for what it is about, again after a
// change of the choice, says what is left out and why, and queues with the
// choice (and «now» when asked).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { json, stubFetch, GB } from '../../../pages/manage/__tests__/optimizeFixtures'
import { CompressSheet, type CompressSheetProps } from '../CompressSheet'

afterEach(() => vi.unstubAllGlobals())

function mount(props: Partial<CompressSheetProps> = {}, estimate: object = { files: 2, bytes: 4 * GB, estBytes: 2 * GB, skipped: { conforms: 1, dolby_vision: 2 } }) {
  const onQueued = vi.fn()
  const onClose = vi.fn()
  const calls = stubFetch((c) => {
    if (c.path === '/api/admin/optimize/estimate') return json(estimate)
    if (c.path === '/api/admin/optimize/jobs') return json({ queued: 2 })
    return undefined
  })
  render(<CompressSheet scope={{ fileIds: [5, 6] }} kinds={['video']} title="Дюна" onClose={onClose} onQueued={onQueued} {...props} />)
  return { calls, onQueued, onClose }
}

describe('CompressSheet', () => {
  it('shows the estimate and the skipped files with their reasons', async () => {
    const { calls } = mount()
    expect(await screen.findByRole('dialog', { name: 'Сжать «Дюна»' })).toBeInTheDocument()
    expect(await screen.findByText('2 файла · 4,0 ГБ → ≈2,0 ГБ')).toBeInTheDocument()
    expect(screen.getByText('Пропущено: Уже соответствует настройкам — 1, Dolby Vision не трогаем — 2')).toBeInTheDocument()
    expect(calls[0]!.body).toEqual({ scope: { fileIds: [5, 6] }, params: { kind: 'video', maxHeight: 0, hevc: true, quality: 'balanced', mp3: '' } })
  })

  it('posts the scope, the choice and «now» when it queues', async () => {
    const { calls, onQueued, onClose } = mount()
    await screen.findByText('2 файла · 4,0 ГБ → ≈2,0 ГБ')
    await userEvent.click(screen.getByRole('button', { name: 'Ограничить разрешение: Не ограничивать' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: '1080p' }))
    await userEvent.click(screen.getByRole('button', { name: 'Качество: Сбалансированное' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Компактное' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Начать сейчас, не дожидаясь окна' }))
    // the estimate is asked again after the choice changed
    await waitFor(() => expect(calls.filter((c) => c.path.endsWith('/estimate')).length).toBeGreaterThanOrEqual(3))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать' }))
    await waitFor(() => expect(onQueued).toHaveBeenCalledWith(2))
    expect(onClose).toHaveBeenCalled()
    expect(calls.find((c) => c.path === '/api/admin/optimize/jobs')!.body).toEqual({
      scope: { fileIds: [5, 6] },
      params: { kind: 'video', maxHeight: 1080, hevc: true, quality: 'compact', mp3: '' },
      now: true,
    })
  })

  it('music: the MP3 bitrate is the choice', async () => {
    const { calls } = mount({ scope: { itemIds: [3] }, kinds: ['audio'], title: 'Группа крови' })
    await screen.findByText('2 файла · 4,0 ГБ → ≈2,0 ГБ')
    expect(screen.queryByText('Качество')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Битрейт MP3: 320 кбит/с' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'V0' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать' }))
    await waitFor(() => expect(calls.some((c) => c.path === '/api/admin/optimize/jobs')).toBe(true))
    expect(calls.find((c) => c.path === '/api/admin/optimize/jobs')!.body).toMatchObject({
      scope: { itemIds: [3] },
      params: { kind: 'audio', mp3: 'v0' },
    })
  })

  it('several titles: the title says how many; a mix of video and music keeps the music to the settings', async () => {
    mount({ scope: { itemIds: [1, 2, 3] }, kinds: ['video', 'audio'], count: 3 })
    expect(await screen.findByRole('dialog', { name: 'Сжать 3 названия' })).toBeInTheDocument()
    expect(screen.getByText('Музыка сжимается по общим настройкам сервера.')).toBeInTheDocument()
  })

  it('a pick of titles is counted as titles, a pick of files as files', async () => {
    mount({ scope: { itemIds: [1, 2, 3, 4, 5] }, kinds: ['video'], count: 5 })
    expect(await screen.findByRole('dialog', { name: 'Сжать 5 названий' })).toBeInTheDocument()
    cleanup()
    mount({ scope: { fileIds: [1, 2] }, kinds: ['video'], count: 2 })
    expect(await screen.findByRole('dialog', { name: 'Сжать 2 файла' })).toBeInTheDocument()
  })

  it('nothing to compress: the button is off', async () => {
    mount({}, { files: 0, bytes: 0, estBytes: 0, skipped: { conforms: 2 } })
    expect(await screen.findByText('Сжимать нечего')).toBeInTheDocument()
    expect(within(screen.getByRole('dialog')).getByRole('button', { name: 'Сжать' })).toBeDisabled()
  })
})
