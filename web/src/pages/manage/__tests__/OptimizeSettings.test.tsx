// «Сжатие медиатеки» in «Обработка»: every rule starts off, a change is saved
// to /api/settings/optimize at once, «Проверить медиатеку» opens the estimate.
// «Когда сжимать»: right after a download, the library by itself, and the hours
// of the library's work (the shared window, any time nobody watches, its own).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { OptimizeSettings } from '../../../api/optimize'
import { OptimizeSection } from '../OptimizeSettings'
import { GB, defaults, json, stubFetch, view } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

// the default matching folds a no-break space into a plain one; the hints keep the one before «%»
const exact = { normalizer: (s: string) => s }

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
    expect(screen.getByRole('switch', { name: 'Сразу после загрузки' })).not.toBeChecked()
    // the MP3 bitrate waits for its rule
    expect(screen.queryByText('Битрейт MP3')).toBeNull()
    expect(screen.getByRole('button', { name: 'Хранить оригиналы: 7 дней' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Минимальная выгода: 15 %' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Оставлять свободным: 10 % диска' })).toBeInTheDocument()
    expect(screen.getByText(/Кодировщик: Intel Quick Sync/)).toBeInTheDocument()
    expect(screen.getByText(/кадры для перемотки, очищенные озвучки и метки заставок/)).toBeInTheDocument()
  })

  it('says under the quality what likeness it holds, and follows the choice', async () => {
    mount()
    expect(await screen.findByText('Сходство с исходником в среднем не ниже 98\u00a0%, в каждой проверенной сцене не ниже 97,5\u00a0%', exact)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Качество: Сбалансированное' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Высокое' }))
    expect(await screen.findByText('Сходство с исходником в среднем не ниже 98,5\u00a0%, в каждой проверенной сцене не ниже 98\u00a0%', exact)).toBeInTheDocument()
    expect(screen.queryByText(/в среднем не ниже 98\u00a0%/, exact)).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Качество: Высокое' }))
    await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Компактное' }))
    expect(await screen.findByText('Сходство с исходником в среднем не ниже 97\u00a0%, в каждой проверенной сцене не ниже 96,5\u00a0%', exact)).toBeInTheDocument()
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

  describe('«Звук видео»', () => {
    it('is off by default with its footer, and the track choice waits for it', async () => {
      mount()
      expect(await screen.findByRole('switch', { name: 'Сжимать тяжёлый звук' })).not.toBeChecked()
      expect(screen.getByText('Звук видео')).toBeInTheDocument()
      expect(screen.getByText(/E-AC-3 640\sкбит\/с/)).toBeInTheDocument()
      expect(screen.getByText(/7\.1 сводится в 5\.1/)).toBeInTheDocument()
      expect(screen.getByText(/от 300\sМБ/)).toBeInTheDocument()
      expect(screen.queryByText('Дорожки')).toBeNull()
    })

    it('turned on is saved with every track kept, then «Русская и оригинал» is saved and explained', async () => {
      const calls = mount()
      await userEvent.click(await screen.findByRole('switch', { name: 'Сжимать тяжёлый звук' }))
      await waitFor(() => expect(puts(calls)).toHaveLength(1))
      expect(puts(calls)[0]!.audio).toEqual({ slim: true, tracks: 'all' })
      await userEvent.click(await screen.findByRole('button', { name: 'Дорожки: Оставить все' }))
      await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Русская и оригинал' }))
      await waitFor(() => expect(puts(calls)).toHaveLength(2))
      expect(puts(calls)[1]!.audio).toEqual({ slim: true, tracks: 'ru_orig' })
      expect(await screen.findByText(/Комментарии и другие языки удаляются/)).toBeInTheDocument()
    })

    it('shows what is saved; a server from before the rule has it off', async () => {
      mount({ ...defaults(), audio: { slim: true, tracks: 'ru_orig' } })
      expect(await screen.findByRole('switch', { name: 'Сжимать тяжёлый звук' })).toBeChecked()
      expect(screen.getByRole('button', { name: 'Дорожки: Русская и оригинал' })).toBeInTheDocument()
    })

    it('a server that sends no audio rule shows it off', async () => {
      const old = defaults()
      delete old.audio
      mount(old)
      expect(await screen.findByRole('switch', { name: 'Сжимать тяжёлый звук' })).not.toBeChecked()
    })
  })

  it('«Сразу после загрузки» says that only new files are taken', async () => {
    const calls = mount()
    expect(await screen.findByText('Новые файлы, добавленные после включения, сжимаются, как только никто не смотрит.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('switch', { name: 'Сразу после загрузки' }))
    await waitFor(() => expect(puts(calls)[0]?.auto).toBe(true))
    expect(puts(calls)[0]?.autoLibrary).toBe(false)
  })

  describe('«Когда сжимать»', () => {
    const WHEN = 'Когда сжимать медиатеку'
    /** The choice's pop-up, which says the short word of the choice made. */
    const when = (now: string) => screen.findByRole('button', { name: `${WHEN}: ${now}` })
    /** Opens it (now showing `now`) and picks the option whose name starts with `option`. */
    const pick = async (now: string, option: string) => {
      await userEvent.click(await when(now))
      await userEvent.click(await screen.findByRole('menuitemradio', { name: new RegExp(`^${option}`) }))
    }

    it('has the two switches and the three choices, the shared window of the heavy tasks being the default', async () => {
      mount()
      expect(await screen.findByRole('heading', { name: 'Когда сжимать' })).toBeInTheDocument()
      expect(screen.getByRole('switch', { name: 'Сразу после загрузки' })).not.toBeChecked()
      expect(screen.getByRole('switch', { name: 'Сжимать медиатеку автоматически' })).not.toBeChecked()
      expect(screen.getByText(/Раз в сутки сервер сам проверяет медиатеку и ставит в очередь то же, что предложит «Проверить медиатеку»/)).toBeInTheDocument()
      await userEvent.click(await when('Как у тяжёлых'))
      expect(screen.getAllByRole('menuitemradio')).toHaveLength(3)
      expect(screen.getByRole('menuitemradio', { name: /^Как у тяжёлых/ })).toHaveAttribute('aria-checked', 'true')
      for (const name of ['Когда не смотрят', 'По расписанию']) expect(screen.getByRole('menuitemradio', { name: new RegExp(`^${name}`) })).toHaveAttribute('aria-checked', 'false')
      await userEvent.keyboard('{Escape}')
      // no hours to set while the shared window is the one
      expect(screen.queryByText(/Время сервера/)).toBeNull()
      expect(screen.getByText(/Часы относятся к старой медиатеке/)).toBeInTheDocument()
    })

    it('«Сжимать медиатеку автоматически» is saved with the rest', async () => {
      const calls = mount()
      await userEvent.click(await screen.findByRole('switch', { name: 'Сжимать медиатеку автоматически' }))
      await waitFor(() => expect(puts(calls)).toHaveLength(1))
      expect(puts(calls)[0]).toMatchObject({ autoLibrary: true, auto: false, when: { mode: 'inherit', windows: [] }, keepDays: 7 })
      expect(screen.getByRole('switch', { name: 'Сжимать медиатеку автоматически' })).toBeChecked()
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
      await userEvent.click(screen.getByRole('switch', { name: 'Сжимать медиатеку автоматически' }))
      await waitFor(() => expect(puts(calls).at(-1)).toMatchObject({ autoLibrary: true }))
      // what is saved has the one window; the one being made is still being made
      expect(puts(calls).at(-1)!.when.windows).toHaveLength(1)
      expect(screen.getAllByRole('group', { name: /^Окно/ })).toHaveLength(2)
      expect(screen.getByText('Выберите дни: без них окно не сохранится.')).toBeInTheDocument()
    })

    it('shows the hours that are saved', async () => {
      const win = { days: [6, 0], from: '23:00', to: '06:00' }
      mount({ ...defaults(), autoLibrary: true, auto: true, when: { mode: 'windows', windows: [win] } })
      expect(await screen.findByRole('switch', { name: 'Сжимать медиатеку автоматически' })).toBeChecked()
      expect(screen.getByRole('switch', { name: 'Сразу после загрузки' })).toBeChecked()
      expect(await when('По расписанию')).toBeInTheDocument()
      expect(screen.getByLabelText('От')).toHaveValue('23:00')
      expect(screen.getByLabelText('До')).toHaveValue('06:00')
    })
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
    await waitFor(() => expect(calls.find((c) => c.path === '/api/admin/optimize/jobs')?.body).toEqual({ scope: { library: true } }))
    await userEvent.click(screen.getByRole('button', { name: 'История' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/processing/compression/history')
  })

  it('«Предложения» opens the suggestions', async () => {
    mount()
    await userEvent.click(await screen.findByRole('button', { name: 'Предложения' }))
    expect(screen.getByTestId('where')).toHaveTextContent('/manage/processing/compression')
  })

  it('«Режим сжатия»: three modes with a line each, normal chosen; fast shows how many files at once', async () => {
    const calls = mount()
    const section = (await screen.findByText('Режим сжатия')).closest('section') as HTMLElement
    const mode = (name: string) => within(section).getByRole('button', { name: new RegExp(`^${name}`) })
    expect(mode('Фоновый')).toHaveAttribute('aria-pressed', 'false')
    expect(mode('Обычный')).toHaveAttribute('aria-pressed', 'true')
    expect(mode('Ускоренный')).toHaveAttribute('aria-pressed', 'false')
    expect(screen.getByText('По одному файлу, сервер почти не нагружен.')).toBeInTheDocument()
    expect(screen.getByText('Пробы качества идут параллельно: быстрее при той же нагрузке на видеокарту.')).toBeInTheDocument()
    expect(screen.getByText(/Несколько файлов одновременно. Быстрее, только если/)).toBeInTheDocument()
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
    mount(old)
    expect(await screen.findByText('Ограничить разрешение')).toBeInTheDocument()
    expect(screen.queryByText('Режим сжатия')).toBeNull()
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
