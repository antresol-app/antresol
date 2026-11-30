// «Предложения для сжатия»: the files the rules would take with what each
// becomes, the picks queued through the jobs API, the files left out in
// groups, and the states (loading, empty, error, an offer with the video rule
// off).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { OptimizeSuggestions as Suggestions } from '../../../api/optimize'
import { OptimizeSuggestions } from '../OptimizeSuggestions'
import { GB, json, stubFetch, suggestion, suggestions } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

function mount(answer: () => Suggestions | Response, onQueue: (body: unknown) => Response = () => json({ queued: 1 })) {
  const calls = stubFetch((c) => {
    if (c.method === 'GET' && c.path === '/api/admin/optimize/suggestions') {
      const a = answer()
      return a instanceof Response ? a : json(a)
    }
    if (c.method === 'POST' && c.path === '/api/admin/optimize/jobs') return onQueue(c.body)
    return undefined
  })
  render(
    <MemoryRouter>
      <OptimizeSuggestions />
    </MemoryRouter>,
  )
  return calls
}

const two = () =>
  suggestions({
    files: [
      suggestion({ fileId: 7, title: 'Дюна', size: 12 * GB, estBytes: 5 * GB }),
      suggestion({ fileId: 9, title: 'Серия', show: 'Мир крошек', season: 2, episode: 6, size: 2 * GB, estBytes: 1 * GB, height: 1080, outHeight: 720, quality: 'compact' }),
    ],
    bytes: 14 * GB,
    estBytes: 6 * GB,
  })

describe('«Предложения для сжатия»', () => {
  it('lists the files with what they are and become, and the total saving', async () => {
    mount(two)
    expect(await screen.findByText('Дюна')).toBeInTheDocument()
    expect(screen.getByTestId('optimize-suggest-summary')).toHaveTextContent('Можно освободить ≈8,0 ГБ2 файла · 14,0 ГБ → ≈6,0 ГБ')
    expect(screen.getByText('H.264 · 1080p · 11,3 Мбит/с → HEVC · Сбалансированное · 6,1 Мбит/с')).toBeInTheDocument()
    expect(screen.getByText('12,0 ГБ → ≈5,0 ГБ')).toBeInTheDocument()
    expect(screen.getByText('−7,0 ГБ · −58 %')).toBeInTheDocument()
    // an episode is named after its show, a smaller picture says so
    expect(screen.getByText(/Мир крошек · .*Серия/)).toBeInTheDocument()
    expect(screen.getByText('H.264 · 1080p · 11,3 Мбит/с → HEVC · 720p · Компактное · 6,1 Мбит/с')).toBeInTheDocument()
  })

  it('names music by its MP3 choice', async () => {
    mount(() => suggestions({ files: [suggestion({ kind: 'audio', title: 'Альбом', codec: 'flac', bitrate: 900_000, quality: 'v0', outBitrate: 0, outHeight: 0 })] }))
    expect(await screen.findByText('FLAC · 900 кбит/с → MP3 · V0')).toBeInTheDocument()
  })

  it('queues the picked files as a hand pick, and reads the list again', async () => {
    let queued = false
    let posted: unknown
    mount(
      () => (queued ? suggestions({ files: two().files.slice(1), bytes: 2 * GB, estBytes: GB, skipped: { queued: 1 } }) : two()),
      (body) => {
        posted = body
        queued = true
        return json({ queued: 1 })
      },
    )
    await screen.findByText('Дюна')
    const queue = screen.getByRole('button', { name: /Сжать выбранные/ })
    expect(queue).toBeDisabled()
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    expect(screen.getByTestId('optimize-suggest-picked')).toHaveTextContent('Выбрано: 1 · освободит ≈7,0 ГБ')
    expect(screen.queryByRole('checkbox', { name: /Начать сейчас/ })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
    await waitFor(() => expect(posted).toEqual({ scope: { fileIds: [7] } }))
    expect(await screen.findByText('В очередь на сжатие поставлен 1 файл')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText('Дюна')).toBeNull())
    expect(screen.getByRole('button', { name: 'Сжать выбранные (0)' })).toBeDisabled()
    expect(screen.getByText('Уже в очереди — 1')).toBeInTheDocument()
  })

  it('«Выбрать все» picks every file, also the ones not shown yet', async () => {
    const files = Array.from({ length: 130 }, (_, i) => suggestion({ fileId: i + 1, title: `Фильм ${i + 1}` }))
    let posted: { scope: { fileIds: number[] } } | undefined
    mount(
      () => suggestions({ files, bytes: 130 * 8 * GB, estBytes: 130 * 4 * GB }),
      (body) => {
        posted = body as typeof posted
        return json({ queued: 130 })
      },
    )
    await screen.findByText('Фильм 1')
    expect(screen.getAllByRole('listitem').filter((li) => li.textContent?.includes('Фильм'))).toHaveLength(100)
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать все (130)' }))
    expect(screen.getByTestId('optimize-suggest-picked')).toHaveTextContent('Выбрано: 130')
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (130)' }))
    await waitFor(() => expect(posted?.scope.fileIds).toHaveLength(130))
    await userEvent.click(await screen.findByRole('button', { name: 'Показать ещё' }))
    expect(screen.getByText('Фильм 130')).toBeInTheDocument()
  })

  it('with the video rule off it is an offer, queued with the offer’s own choice', async () => {
    let posted: unknown
    mount(
      () => suggestions({ preview: true, videoRule: false, videoParams: { kind: 'video', maxHeight: 1080, hevc: true, quality: 'compact', mp3: '' } }),
      (body) => ((posted = body), json({ queued: 1 })),
    )
    expect(await screen.findByText(/Сжатие видео выключено в настройках/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
    await waitFor(() => expect(posted).toEqual({ scope: { fileIds: [5] }, params: { kind: 'video', maxHeight: 1080, hevc: true, quality: 'compact', mp3: '' } }))
  })

  it('says why the others are left out, in groups', async () => {
    mount(() =>
      suggestions({
        skipped: { addon: 3, hardlink: 120, conforms: 40, not_worth: 12, dolby_vision: 2, interlaced: 1, no_probe: 4, missing: 1, tried: 2, brand_new_code: 5 },
        musicRule: false,
      }),
    )
    await screen.findByText('Дюна')
    const left = (id: string) => screen.getByTestId(`optimize-suggest-left-${id}`)
    expect(left('held')).toHaveTextContent('123')
    expect(left('efficient')).toHaveTextContent('40')
    expect(left('notWorth')).toHaveTextContent('12')
    expect(left('unsupported')).toHaveTextContent('3')
    expect(left('unprobed')).toHaveTextContent('4')
    expect(left('other')).toHaveTextContent('8')
    expect(screen.getByText('Файл принадлежит расширению — 3, У файла есть жёсткие ссылки — 120')).toBeInTheDocument()
    expect(screen.getByText('Сжатие сэкономило бы меньше 15 % размера')).toBeInTheDocument()
    expect(screen.getByText(/Сведений о файле пока нет/)).toBeInTheDocument()
    // a code this app does not know is shown as it is
    expect(screen.getByText(/brand_new_code — 5/)).toBeInTheDocument()
    expect(screen.getByTestId('optimize-suggest-music-off')).toBeInTheDocument()
  })

  it('has a loading, an empty and a failed state', async () => {
    mount(() => suggestions({ files: [], bytes: 0, estBytes: 0, skipped: { conforms: 7 } }))
    expect(screen.getByRole('status')).toHaveTextContent('Считаем, что можно сжать')
    expect(await screen.findByText('Предложить нечего')).toBeInTheDocument()
    expect(screen.queryByRole('toolbar')).toBeNull()
    expect(screen.getByTestId('optimize-suggest-left-efficient')).toHaveTextContent('7')
  })

  it('says it when the suggestions could not be read, and tries again', async () => {
    let fail = true
    mount(() => (fail ? json({ error: 'Что-то пошло не так' }, 500) : two()))
    expect(await screen.findByRole('alert')).toHaveTextContent('Что-то пошло не так')
    fail = false
    await userEvent.click(within(screen.getByRole('alert')).getByRole('button', { name: 'Повторить' }))
    expect(await screen.findByText('Дюна')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('shows a refusal to queue and keeps the picks', async () => {
    mount(two, () => json({ error: 'Не удалось' }, 500))
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: 'Выбрать «Дюна»' })).toBeChecked()
  })
})
