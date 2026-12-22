// «Сжатие медиатеки» in «Обработка»: every rule starts off, a change is saved
// to /api/settings/optimize at once, «Проверить медиатеку» opens the estimate.
// New files and the whole library by themselves, the hours of the library's work
// (the shared window, any time nobody watches, its own); the rare settings are
// on «Дополнительно» (`advanced`).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { OptimizeSettings } from '../../../api/optimize'
import { OptimizeSection } from '../OptimizeSettings'
import { GB, defaults, json, stubFetch, view } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

function mount(settings: OptimizeSettings = defaults(), extra: Partial<ReturnType<typeof view>> = {}, advanced = false) {
  const calls = stubFetch((c) => {
    if (c.method === 'GET' && c.path === '/api/settings/optimize') return json(view({ settings, ...extra }))
    if (c.method === 'PUT') return json(c.body)
    if (c.path === '/api/admin/optimize/jobs') return json({ queued: 3 })
    if (c.path === '/api/admin/optimize/estimate') return json({ files: 3, bytes: 3 * GB, estBytes: 1 * GB, skipped: { conforms: 2 } })
    return undefined
  })
  render(
    <MemoryRouter>
      <OptimizeSection advanced={advanced} />
    </MemoryRouter>,
  )
  return calls
}

const puts = (calls: ReturnType<typeof mount>) => calls.filter((c) => c.method === 'PUT').map((c) => c.body as OptimizeSettings)

describe('«Сжатие медиатеки»: settings', () => {
  it('shows every rule off by default; the rare settings are a link away', async () => {
    mount()
    expect(await screen.findByText('Предел разрешения')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Предел разрешения: Не ограничивать' })).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: 'Переводить в HEVC' })).not.toBeChecked()
    expect(screen.getByRole('switch', { name: 'Музыку без потерь — в MP3' })).not.toBeChecked()
    expect(screen.getByRole('switch', { name: 'Новые файлы' })).not.toBeChecked()
    // the MP3 bitrate waits for its rule
    expect(screen.queryByText('Битрейт MP3')).toBeNull()
    expect(screen.getByRole('button', { name: 'Хранить оригиналы: 7 дней' })).toBeInTheDocument()
    expect(screen.getByText('Потом сжатие уже не отменить.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Дополнительно' })).toHaveAttribute('href', '/manage/settings/processing/advanced')
    expect(screen.queryByText('Минимальная выгода')).toBeNull()
    expect(screen.queryByText('Режим сжатия')).toBeNull()
  })

  it('«Дополнительно» has the least saving, the free space and the encoder, saved when changed', async () => {
    const calls = mount(defaults(), {}, true)
    await userEvent.click(await screen.findByRole('button', { name: 'Минимальная выгода: 15 %' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: '25 %' }))
    await userEvent.click(screen.getByRole('button', { name: 'Оставлять свободным: 10 % диска' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: '20 % диска' }))
    await waitFor(() => expect(puts(calls)).toHaveLength(2))
    expect(puts(calls)[1]).toMatchObject({ minSavingPct: 25, freeFloorPct: 20, keepDays: 7 })
    expect(screen.getByText('Кодировщик').closest('li')).toHaveTextContent('Intel Quick Sync')
  })

  it('names the CPU and the other GPU encoder', async () => {
    mount(defaults(), { encoder: 'software' }, true)
    expect(await screen.findByText('Процессор (медленно)')).toBeInTheDocument()
  })

  it('a change is saved at once with the rest of the settings', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('switch', { name: 'Переводить в HEVC' }))
    await waitFor(() => expect(puts(calls)).toHaveLength(1))
    expect(puts(calls)[0]!.video).toEqual({ maxHeight: 0, hevc: true, quality: 'balanced' })
    expect(puts(calls)[0]!.keepDays).toBe(7)
    expect(screen.getByRole('switch', { name: 'Переводить в HEVC' })).toBeChecked()
  })

  it('a menu choice is saved: the resolution cap, the original kept for 14 days', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('button', { name: 'Предел разрешения: Не ограничивать' }))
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

  describe('«Звук видео»', () => {
    it('is off by default, with no footer, and the track choice waits for it', async () => {
      mount()
      expect(await screen.findByRole('switch', { name: 'Компактные звуковые дорожки' })).not.toBeChecked()
      expect(screen.getByRole('heading', { name: 'Звук' })).toBeInTheDocument()
      expect(screen.queryByText(/Dolby Atmos/)).toBeNull()
      expect(screen.queryByText('Оставлять дорожки')).toBeNull()
    })

    it('turned on is saved with every track kept, then «Русская и оригинал» is saved and explained', async () => {
      const calls = mount()
      await userEvent.click(await screen.findByRole('switch', { name: 'Компактные звуковые дорожки' }))
      await waitFor(() => expect(puts(calls)).toHaveLength(1))
      expect(puts(calls)[0]!.audio).toEqual({ slim: true, tracks: 'all' })
      expect(screen.getByText('Dolby Atmos и 7.1 не сохраняются.')).toBeInTheDocument()
      await userEvent.click(await screen.findByRole('button', { name: 'Оставлять дорожки: Оставить все' }))
      await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Русская и оригинал' }))
      await waitFor(() => expect(puts(calls)).toHaveLength(2))
      expect(puts(calls)[1]!.audio).toEqual({ slim: true, tracks: 'ru_orig' })
      expect(await screen.findByText('Dolby Atmos, 7.1, комментарии и другие языки не сохраняются.')).toBeInTheDocument()
    })

    it('shows what is saved; a server from before the rule has it off', async () => {
      mount({ ...defaults(), audio: { slim: true, tracks: 'ru_orig' } })
      expect(await screen.findByRole('switch', { name: 'Компактные звуковые дорожки' })).toBeChecked()
      expect(screen.getByRole('button', { name: 'Оставлять дорожки: Русская и оригинал' })).toBeInTheDocument()
    })

    it('a server that sends no audio rule shows it off', async () => {
      const old = defaults()
      delete old.audio
      mount(old)
      expect(await screen.findByRole('switch', { name: 'Компактные звуковые дорожки' })).not.toBeChecked()
    })
  })

  it('«Новые файлы» is saved on its own', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('switch', { name: 'Новые файлы' }))
    await waitFor(() => expect(puts(calls)[0]?.auto).toBe(true))
    expect(puts(calls)[0]?.autoLibrary).toBe(false)
  })

  describe('«Когда сжимать»', () => {
    const WHEN = 'Расписание медиатеки'
    /** The choice's pop-up, which says the short word of the choice made. */
    const when = (now: string) => screen.findByRole('button', { name: `${WHEN}: ${now}` })
    /** Opens it (now showing `now`) and picks the option whose name starts with `option`. */
    const pick = async (now: string, option: string) => {
      await userEvent.click(await when(now))
      await userEvent.click(await screen.findByRole('menuitemradio', { name: new RegExp(`^${option}`) }))
    }

    it('has the two switches and the three choices, the shared window of the heavy tasks being the default', async () => {
      mount()
      expect(await screen.findByRole('switch', { name: 'Новые файлы' })).not.toBeChecked()
      expect(screen.getByRole('switch', { name: 'Вся медиатека' })).not.toBeChecked()
      await userEvent.click(await when('Как у тяжёлых'))
      expect(screen.getAllByRole('menuitemradio')).toHaveLength(3)
      expect(screen.getByRole('menuitemradio', { name: /^Как у тяжёлых/ })).toHaveAttribute('aria-checked', 'true')
      for (const name of ['Когда не смотрят', 'По расписанию']) expect(screen.getByRole('menuitemradio', { name: new RegExp(`^${name}`) })).toHaveAttribute('aria-checked', 'false')
      await userEvent.keyboard('{Escape}')
      // no hours to set while the shared window is the one
      expect(screen.queryByText(/Время сервера/)).toBeNull()
    })

    it('«Вся медиатека» is saved with the rest', async () => {
      const calls = mount()
      await userEvent.click(await screen.findByRole('switch', { name: 'Вся медиатека' }))
      await waitFor(() => expect(puts(calls)).toHaveLength(1))
      expect(puts(calls)[0]).toMatchObject({ autoLibrary: true, auto: false, when: { mode: 'inherit', windows: [] }, keepDays: 7 })
      expect(screen.getByRole('switch', { name: 'Вся медиатека' })).toBeChecked()
    })

    it('«Когда никто не смотрит» is saved, with no hours to set', async () => {
      const calls = mount()
      await pick('Как у тяжёлых', 'Когда не смотрят')
      await waitFor(() => expect(puts(calls)).toHaveLength(1))
      expect(puts(calls)[0]!.when).toEqual({ mode: 'now', windows: [] })
      expect(screen.queryByText(/Время сервера/)).toBeNull()
    })

    it('«По расписанию» brings the hours in the server’s zone, saves them and keeps them when the choice goes back', async () => {
      const calls = mount()
      await pick('Как у тяжёлых', 'По расписанию')
      expect(await screen.findByText('Время сервера (Europe/Moscow, UTC+3)')).toBeInTheDocument()
      const first = { days: [0, 1, 2, 3, 4, 5, 6], from: '01:00', to: '07:00' }
      await waitFor(() => expect(puts(calls)).toHaveLength(1))
      expect(puts(calls)[0]!.when).toEqual({ mode: 'windows', windows: [first] })
      // a window added is not saved until it has a day; the choice of days is the editor's
      await userEvent.click(screen.getByRole('button', { name: 'Добавить окно' }))
      expect(await screen.findByText('Выберите дни: без них окно не сохранится.')).toBeInTheDocument()
      await userEvent.click(within(screen.getByRole('group', { name: 'Окно 2' })).getByRole('button', { name: 'сб' }))
      await waitFor(() => expect(puts(calls).at(-1)!.when.windows).toHaveLength(2))
      expect(puts(calls).at(-1)!.when.windows[1]).toMatchObject({ days: [6] })
      // back to the shared window: the hours stay for the way back
      await pick('По расписанию', 'Как у тяжёлых')
      await waitFor(() => expect(puts(calls).at(-1)!.when.mode).toBe('inherit'))
      expect(puts(calls).at(-1)!.when.windows).toHaveLength(2)
      expect(screen.queryByText(/Время сервера/)).toBeNull()
      await pick('Как у тяжёлых', 'По расписанию')
      expect(await screen.findAllByRole('group', { name: /^Окно/ })).toHaveLength(2)
    })

    it('keeps a window that has no day yet on the screen through another change', async () => {
      const calls = mount({ ...defaults(), when: { mode: 'windows', windows: [{ days: [1], from: '01:00', to: '05:00' }] } })
      await userEvent.click(await screen.findByRole('button', { name: 'Добавить окно' }))
      expect(await screen.findByText('Выберите дни: без них окно не сохранится.')).toBeInTheDocument()
      await userEvent.click(screen.getByRole('switch', { name: 'Вся медиатека' }))
      await waitFor(() => expect(puts(calls).at(-1)).toMatchObject({ autoLibrary: true }))
      // what is saved has the one window; the one being made is still being made
      expect(puts(calls).at(-1)!.when.windows).toHaveLength(1)
      expect(screen.getAllByRole('group', { name: /^Окно/ })).toHaveLength(2)
      expect(screen.getByText('Выберите дни: без них окно не сохранится.')).toBeInTheDocument()
    })

    it('shows the hours that are saved', async () => {
      const win = { days: [6, 0], from: '23:00', to: '06:00' }
      mount({ ...defaults(), autoLibrary: true, auto: true, when: { mode: 'windows', windows: [win] } })
      expect(await screen.findByRole('switch', { name: 'Вся медиатека' })).toBeChecked()
      expect(screen.getByRole('switch', { name: 'Новые файлы' })).toBeChecked()
      expect(await when('По расписанию')).toBeInTheDocument()
      expect(screen.getByLabelText('От')).toHaveValue('23:00')
      expect(screen.getByLabelText('До')).toHaveValue('06:00')
    })
  })

  it('«Проверить медиатеку» shows the estimate of the whole library and queues it', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('button', { name: 'Проверить медиатеку' }))
    const sheet = await screen.findByRole('dialog', { name: 'Проверить медиатеку' })
    expect(await within(sheet).findByText('3 файла · 3,0 ГБ → ≈1,0 ГБ')).toBeInTheDocument()
    expect(within(sheet).getByText('Пропущено: Уже соответствует настройкам — 2')).toBeInTheDocument()
    expect(calls.find((c) => c.path === '/api/admin/optimize/estimate')!.body).toEqual({ scope: { library: true } })
    await userEvent.click(within(sheet).getByRole('button', { name: 'Сжать всё' }))
    await waitFor(() => expect(calls.find((c) => c.path === '/api/admin/optimize/jobs')?.body).toEqual({ scope: { library: true } }))
    expect(await screen.findByText('В очередь на сжатие поставлено 3 файла')).toBeInTheDocument()
  })

  it('«Режим сжатия»: three modes, normal chosen; fast shows how many files at once', async () => {
    const calls = mount(defaults(), {}, true)
    const section = (await screen.findByText('Режим сжатия')).closest('section') as HTMLElement
    const mode = (name: string) => within(section).getByRole('button', { name: new RegExp(`^${name}`) })
    expect(mode('Фоновый')).toHaveAttribute('aria-pressed', 'false')
    expect(mode('Обычный')).toHaveAttribute('aria-pressed', 'true')
    expect(mode('Ускоренный')).toHaveAttribute('aria-pressed', 'false')
    // the number of files is the fast mode's alone
    expect(screen.queryByText('Файлов одновременно')).toBeNull()

    await userEvent.click(mode('Ускоренный'))
    await waitFor(() => expect(puts(calls)).toHaveLength(1))
    expect(puts(calls)[0]).toMatchObject({ pace: 'fast', parallel: 2 })
    expect(mode('Ускоренный')).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(screen.getByRole('button', { name: 'Файлов одновременно: 2' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: '3' }))
    await waitFor(() => expect(puts(calls)).toHaveLength(2))
    expect(puts(calls)[1]).toMatchObject({ pace: 'fast', parallel: 3 })

    await userEvent.click(mode('Фоновый'))
    await waitFor(() => expect(puts(calls)).toHaveLength(3))
    // the number stays for a return to fast
    expect(puts(calls)[2]).toMatchObject({ pace: 'background', parallel: 3 })
    expect(screen.queryByText('Файлов одновременно')).toBeNull()
  })

  it('a server from before «Режим сжатия» does not show it', async () => {
    const old = defaults()
    delete old.pace
    delete old.parallel
    mount(old, {}, true)
    expect(await screen.findByText('Минимальная выгода')).toBeInTheDocument()
    expect(screen.queryByText('Режим сжатия')).toBeNull()
  })

  it('a refused save is said, and the rows show what the server holds', async () => {
    stubFetch((c) => (c.method === 'PUT' ? json({ error: 'Диск недоступен' }, 500) : json(view())))
    render(
      <MemoryRouter>
        <OptimizeSection />
      </MemoryRouter>,
    )
    await userEvent.click(await screen.findByRole('switch', { name: 'Переводить в HEVC' }))
    expect(await screen.findByText('Диск недоступен')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('switch', { name: 'Переводить в HEVC' })).not.toBeChecked())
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
