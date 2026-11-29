// «Сжатие медиатеки» in «Обработка»: every rule starts off, a change is saved
// to /api/settings/optimize at once, the schedule's windows are edited in the
// server's time zone, «Проверить медиатеку» opens the estimate.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within, fireEvent } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { OptimizeSettings } from '../../../api/optimize'
import { OptimizeSection } from '../OptimizeSettings'
import { GB, defaults, json, stubFetch, view } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

function Where() {
  return <output data-testid="where">{useLocation().pathname}</output>
}

function mount(settings: OptimizeSettings = defaults(), extra: Partial<ReturnType<typeof view>> = {}) {
  const calls = stubFetch((c) => {
    if (c.method === 'GET' && c.path === '/api/settings/optimize') return json(view({ settings, ...extra }))
    if (c.method === 'PUT') return json(c.body)
    if (c.path === '/api/admin/optimize/estimate') return json({ files: 3, bytes: 3 * GB, estBytes: 1 * GB, skipped: { conforms: 2 } })
    return undefined
  })
  render(
    <MemoryRouter initialEntries={['/manage/settings/processing']}>
      <Routes>
        <Route path="/manage/settings/processing" element={<OptimizeSection title="Сжатие медиатеки" />} />
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  )
  return calls
}

const puts = (calls: ReturnType<typeof mount>) => calls.filter((c) => c.method === 'PUT').map((c) => c.body as OptimizeSettings)

describe('«Сжатие медиатеки»: settings', () => {
  it('shows every rule off by default and the encoder in the footer', async () => {
    mount()
    expect(await screen.findByText('Ограничить разрешение')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Ограничить разрешение: Не ограничивать' })).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: 'Перекодировать H.264 в HEVC' })).not.toBeChecked()
    expect(screen.getByRole('switch', { name: 'Музыку без потерь — в MP3' })).not.toBeChecked()
    expect(screen.getByRole('switch', { name: 'Сжимать новые файлы автоматически' })).not.toBeChecked()
    // the MP3 bitrate waits for its rule
    expect(screen.queryByText('Битрейт MP3')).toBeNull()
    expect(screen.getByRole('button', { name: 'Хранить оригиналы: 7 дней' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Минимальная выгода: 15 %' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Оставлять свободным: 10 % диска' })).toBeInTheDocument()
    expect(screen.getByText(/Кодировщик: Intel Quick Sync/)).toBeInTheDocument()
    expect(screen.getByText(/кадры для перемотки, очищенные озвучки и метки заставок/)).toBeInTheDocument()
  })

  it('names the CPU and the other GPU encoder', async () => {
    mount(defaults(), { encoder: 'software' })
    expect(await screen.findByText(/Кодировщик: Процессор \(медленно\)/)).toBeInTheDocument()
  })

  it('a change is saved at once with the rest of the settings', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('switch', { name: 'Перекодировать H.264 в HEVC' }))
    await waitFor(() => expect(puts(calls)).toHaveLength(1))
    expect(puts(calls)[0]!.video).toEqual({ maxHeight: 0, hevc: true, quality: 'balanced' })
    expect(puts(calls)[0]!.keepDays).toBe(7)
    expect(screen.getByRole('switch', { name: 'Перекодировать H.264 в HEVC' })).toBeChecked()
  })

  it('a menu choice is saved: the resolution cap, the original kept for 14 days', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('button', { name: 'Ограничить разрешение: Не ограничивать' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: '1080p' }))
    await userEvent.click(screen.getByRole('button', { name: 'Хранить оригиналы: 7 дней' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: '14 дней' }))
    await waitFor(() => expect(puts(calls)).toHaveLength(2))
    // the second change builds on the first
    expect(puts(calls)[1]).toMatchObject({ video: { maxHeight: 1080 }, keepDays: 14 })
  })

  it('«Музыку без потерь — в MP3» brings the bitrate', async () => {
    mount()
    await userEvent.click(await screen.findByRole('switch', { name: 'Музыку без потерь — в MP3' }))
    expect(await screen.findByRole('button', { name: 'Битрейт MP3: 320 кбит/с' })).toBeInTheDocument()
  })

  it('«Сжимать новые файлы автоматически» says that only new files are taken', async () => {
    const calls = mount()
    expect(await screen.findByText('Берутся только файлы, добавленные после включения. Остальную медиатеку — кнопкой «Проверить медиатеку».')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('switch', { name: 'Сжимать новые файлы автоматически' }))
    await waitFor(() => expect(puts(calls)[0]?.auto).toBe(true))
  })

  it('the schedule is saved with the server time zone shown', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('radio', { name: 'По расписанию' }))
    expect(await screen.findByText('Время сервера (Europe/Berlin, UTC+1)')).toBeInTheDocument()
    await waitFor(() => expect(puts(calls)[0]!.schedule).toEqual({ mode: 'windows', windows: [{ days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '06:00' }] }))
    fireEvent.change(within(screen.getByRole('group', { name: 'Окно 1' })).getByLabelText('До'), { target: { value: '05:00' } })
    await waitFor(() => expect(puts(calls).at(-1)!.schedule.windows[0]!.to).toBe('05:00'))
  })

  it('a fresh install sends no list of windows: «По расписанию» still opens', async () => {
    const fresh = defaults()
    ;(fresh.schedule as { windows: unknown }).windows = null
    const calls = mount(fresh)
    await userEvent.click(await screen.findByRole('radio', { name: 'По расписанию' }))
    expect(await screen.findByText('Время сервера (Europe/Berlin, UTC+1)')).toBeInTheDocument()
    await waitFor(() => expect(puts(calls)[0]!.schedule.windows).toHaveLength(1))
  })

  it('names the offset alone when the server knows no zone name', async () => {
    const s = defaults()
    s.schedule = { mode: 'windows', windows: [{ days: [1], from: '01:00', to: '06:00' }] }
    mount(s, { timeZone: '', utcOffset: 'UTC+3' })
    expect(await screen.findByText('Время сервера (UTC+3)')).toBeInTheDocument()
  })

  it('says what was freed and when the kept originals go', async () => {
    mount(defaults(), { totals: { freed: 12 * GB, pendingOriginals: 6 * GB, pendingSaving: 3 * GB, nextPurge: '2026-12-05T12:00:00Z', queued: 0 } })
    expect(await screen.findByText(/Освобождено 12,0 ГБ · ещё 3,0 ГБ освободится 5 декабря/)).toBeInTheDocument()
  })

  it('«Проверить медиатеку» shows the estimate of the whole library; «История» opens the jobs', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('button', { name: 'Проверить медиатеку' }))
    const sheet = await screen.findByRole('dialog', { name: 'Проверить медиатеку' })
    expect(await within(sheet).findByText('3 файла · 3,0 ГБ → ≈1,0 ГБ')).toBeInTheDocument()
    expect(within(sheet).getByText('Пропущено: Уже соответствует настройкам — 2')).toBeInTheDocument()
    expect(calls.find((c) => c.path === '/api/admin/optimize/estimate')!.body).toEqual({ scope: { library: true } })
    await userEvent.click(within(sheet).getByRole('button', { name: 'Сжать всё' }))
    await waitFor(() => expect(calls.find((c) => c.path === '/api/admin/optimize/jobs')?.body).toEqual({ scope: { library: true }, now: false }))
    await userEvent.click(screen.getByRole('button', { name: 'История' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/optimize')
  })

  it('a failed load says so', async () => {
    stubFetch(() => json({ error: 'нет' }, 500))
    render(
      <MemoryRouter>
        <OptimizeSection />
      </MemoryRouter>,
    )
    expect(await screen.findByRole('alert')).toBeInTheDocument()
  })
})
