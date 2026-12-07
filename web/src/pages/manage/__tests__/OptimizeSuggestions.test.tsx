// «Предложения для сжатия»: the files the rules would take with what each
// becomes, the picks queued through the jobs API, the files left out in
// groups, and the states (loading, empty, error, an offer with the video rule
// off).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { OptimizeJob, OptimizeSkippedFile, OptimizeSkippedList, OptimizeSuggestions as Suggestions } from '../../../api/optimize'
import { OptimizeSuggestions } from '../OptimizeSuggestions'
import { GB, job, json, SAVINGS_PATH, savings, stubFetch, suggestion, suggestions } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

const noQueue = { jobs: [] as OptimizeJob[], totals: { freed: 0, pendingOriginals: 0, pendingSaving: 0, nextPurge: null, queued: 0 } }

function mount(
  answer: () => Suggestions | Response,
  onQueue: (body: unknown) => Response = () => json({ queued: 1 }),
  queue: () => { jobs: OptimizeJob[]; totals: typeof noQueue.totals } = () => noQueue,
  onPost: (path: string) => Response = () => new Response(null, { status: 204 }),
  skipped: (reasons: string[]) => OptimizeSkippedList | Response = () => ({ files: [], total: 0, bytes: 0 }),
) {
  const calls = stubFetch((c) => {
    if (c.method === 'GET' && c.path === SAVINGS_PATH) return json(savings())
    if (c.method === 'GET' && c.path === '/api/admin/optimize/suggestions') {
      const a = answer()
      return a instanceof Response ? a : json(a)
    }
    if (c.method === 'GET' && c.path.startsWith('/api/admin/optimize/jobs?')) return json(queue())
    if (c.method === 'GET' && c.path.startsWith('/api/admin/optimize/skipped')) {
      const a = skipped((new URL(c.path, 'http://x').searchParams.get('reasons') ?? '').split(',').filter(Boolean))
      return a instanceof Response ? a : json(a)
    }
    if (c.method === 'POST' && c.path === '/api/admin/optimize/jobs') return onQueue(c.body)
    if (c.method === 'POST') return onPost(c.path)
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
  it('the card of what compression saved is the first thing under the title', async () => {
    mount(two)
    const card = await screen.findByTestId('optimize-savings')
    expect(within(card).getByRole('heading', { name: 'Сжатие сэкономило 5,0 ГБ' })).toBeInTheDocument()
    const title = screen.getByRole('heading', { level: 2, name: 'Предложения для сжатия' })
    // after the title, before the queue and the list
    expect(title.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(await screen.findByText('Дюна')).toBeInTheDocument()
    expect(card.compareDocumentPosition(screen.getByText('Дюна')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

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

  it('queueing reads the card of what compression saved again, with the list', async () => {
    const calls = mount(two)
    await screen.findByText('Дюна')
    await screen.findByTestId('optimize-savings')
    const before = calls.filter((c) => c.path === SAVINGS_PATH).length
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
    await waitFor(() => expect(calls.filter((c) => c.path === SAVINGS_PATH).length).toBeGreaterThan(before))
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

  describe('«В очереди»', () => {
    const running = () =>
      job({
        id: 11, fileId: 21, title: 'Дождь', state: 'running', sizeBefore: 12 * GB, sizeAfter: 0, estAfter: 5 * GB, canRevert: false, origUntil: null, finishedAt: null,
        startedAt: '2026-12-06T10:00:00Z', progress: 37, eta: 600,
        file: suggestion({ fileId: 21, title: 'Дождь', show: 'Лес', season: 1, episode: 3, size: 12 * GB, estBytes: 5 * GB, height: 1080, outHeight: 720, quality: 'compact' }),
      })
    const waiting = () =>
      job({
        id: 12, fileId: 8, title: 'Брат', state: 'queued', sizeBefore: 4 * GB, sizeAfter: 0, estAfter: 2 * GB, canRevert: false, origUntil: null, finishedAt: null,
        file: suggestion({ fileId: 8, title: 'Брат', size: 4 * GB, estBytes: 2 * GB }),
      })
    const totals = { ...noQueue.totals, queued: 1 }

    it('shows the running job as a card with its progress, and the queued one beside it, over the suggestions', async () => {
      const calls = mount(two, undefined, () => ({ jobs: [running(), waiting()], totals }))
      const heading = await screen.findByRole('heading', { name: 'В очереди' })
      expect(calls.some((c) => c.path.startsWith('/api/admin/optimize/jobs?') && c.path.includes('state=active'))).toBe(true)
      // the same card as a suggestion: the name, what it is → what it becomes, the sizes
      const card = screen.getByText(/Лес · .*Дождь/, { selector: '[class*=label]' }).closest('li') as HTMLElement
      expect(within(card).getByText('H.264 · 1080p · 11,3 Мбит/с → HEVC · 720p · Компактное · 6,1 Мбит/с')).toBeInTheDocument()
      expect(within(card).getByText('12,0 ГБ → ≈5,0 ГБ')).toBeInTheDocument()
      // how far it is, and what is left
      const bar = within(card).getByRole('progressbar', { name: /Ход сжатия/ })
      expect(bar).toHaveAttribute('aria-valuenow', '37')
      expect(within(card).getByRole('status')).toHaveTextContent(/Сжимается · 37\s?% · осталось ≈10 мин/)
      expect(within(card).getByRole('button', { name: 'Отменить' })).toBeEnabled()
      // a queued one waits: no bar, a cancel button
      const wait = screen.getByText('Брат', { selector: '[class*=label]' }).closest('li') as HTMLElement
      expect(within(wait).queryByRole('progressbar')).toBeNull()
      expect(within(wait).getByRole('button', { name: 'Отменить' })).toBeInTheDocument()
      // above the suggestions
      const suggestionsTotal = await screen.findByTestId('optimize-suggest-summary')
      expect(heading.compareDocumentPosition(suggestionsTotal) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    })

    it('«Отменить» cancels the job and reads the queue and the suggestions again', async () => {
      let cancelled = false
      const calls = mount(
        two,
        undefined,
        () => ({ jobs: cancelled ? [running()] : [running(), waiting()], totals }),
        (path) => {
          if (path === '/api/admin/optimize/jobs/12/cancel') cancelled = true
          return new Response(null, { status: 204 })
        },
      )
      const wait = (await screen.findByText('Брат', { selector: '[class*=label]' })).closest('li') as HTMLElement
      await userEvent.click(within(wait).getByRole('button', { name: 'Отменить' }))
      await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/admin/optimize/jobs/12/cancel')).toBe(true))
      await waitFor(() => expect(screen.queryByText('Брат', { selector: '[class*=label]' })).toBeNull())
      expect(calls.filter((c) => c.path === '/api/admin/optimize/suggestions').length).toBeGreaterThan(1)
    })

    it('a running job that is cancelled says «Отменяется…» until it leaves the queue, and cannot be cancelled twice', async () => {
      let stopped = false
      const calls = mount(
        two,
        undefined,
        () => ({ jobs: stopped ? [] : [running()], totals: noQueue.totals }),
        () => new Response(null, { status: 204 }),
      )
      await userEvent.click(await screen.findByRole('button', { name: 'Отменить' }))
      await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/admin/optimize/jobs/11/cancel')).toBe(true))
      // the worker has not stopped yet: the card is still there, as a job being cancelled
      const card = (await screen.findByText(/Лес · .*Дождь/, { selector: '[class*=label]' })).closest('li') as HTMLElement
      await waitFor(() => expect(within(card).getByRole('status')).toHaveTextContent('Отменяется…'))
      expect(within(card).getByRole('button', { name: 'Отменить' })).toBeDisabled()
      // gone from the queue: gone from the page
      stopped = true
      document.dispatchEvent(new Event('visibilitychange'))
      await waitFor(() => expect(screen.queryByRole('heading', { name: 'В очереди' })).toBeNull())
    })

    it('a job that leaves the queue on its own reads the suggestions again', async () => {
      let over = false
      const calls = mount(two, undefined, () => ({ jobs: over ? [running()] : [running(), waiting()], totals }))
      await screen.findByText('Брат', { selector: '[class*=label]' })
      const before = calls.filter((c) => c.path === '/api/admin/optimize/suggestions').length
      over = true // the worker finished it
      document.dispatchEvent(new Event('visibilitychange'))
      await waitFor(() => expect(screen.queryByText('Брат', { selector: '[class*=label]' })).toBeNull())
      await waitFor(() => expect(calls.filter((c) => c.path === '/api/admin/optimize/suggestions').length).toBeGreaterThan(before))
    })

    it('says a refusal in words, and shows no section when nothing is queued', async () => {
      mount(two, undefined, () => ({ jobs: [running()], totals: noQueue.totals }), () => json({ error: 'not_cancellable' }, 409))
      await userEvent.click(await screen.findByRole('button', { name: 'Отменить' }))
      expect(await screen.findByRole('alert')).toHaveTextContent('Задачу уже нельзя отменить')
    })

    it('has no «В очереди» when the queue is empty', async () => {
      mount(two)
      await screen.findByText('Дюна')
      expect(screen.queryByRole('heading', { name: 'В очереди' })).toBeNull()
    })

    it('after queuing a file its card shows in the queue at once', async () => {
      let queued = false
      mount(
        two,
        () => ((queued = true), json({ queued: 1 })),
        () => ({ jobs: queued ? [waiting()] : [], totals }),
      )
      await userEvent.click(await screen.findByRole('checkbox', { name: 'Выбрать «Дюна»' }))
      await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (1)' }))
      expect(await screen.findByRole('heading', { name: 'В очереди' })).toBeInTheDocument()
      expect(screen.getByText('Брат', { selector: '[class*=label]' })).toBeInTheDocument()
    })
  })

  describe('«Не предлагается»: the files of a group', () => {
    const file = (patch: Partial<OptimizeSkippedFile>): OptimizeSkippedFile => ({
      fileId: 1, title: 'Фильм', show: '', season: 0, episode: 0, kind: 'video', size: 5 * GB, durationMs: 7_200_000, codec: 'h264', width: 1920, height: 1080,
      bitrate: 11_300_000, reason: 'addon', ...patch,
    })
    const left = { addon: 1, hardlink: 1, conforms: 1, tried: 1 }

    it('tapping a group lists its files as cards, each with its reason in words', async () => {
      const asked: string[][] = []
      mount(
        () => suggestions({ skipped: left }),
        undefined,
        undefined,
        undefined,
        (reasons) => {
          asked.push(reasons)
          return {
            files: [
              file({ fileId: 1, title: 'Дюна', reason: 'addon', size: 9 * GB }),
              file({ fileId: 2, title: 'Серия', show: 'Мир крошек', season: 2, episode: 6, reason: 'hardlink', size: 3 * GB, codec: 'hevc', bitrate: 0 }),
            ],
            total: 2,
            bytes: 12 * GB,
          }
        },
      )
      await userEvent.click(await screen.findByRole('button', { name: /Заняты расширением или жёсткой ссылкой/ }))
      const sheet = await screen.findByRole('dialog', { name: 'Заняты расширением или жёсткой ссылкой' })
      // one request, for the codes of the group
      await waitFor(() => expect(asked).toHaveLength(1))
      expect(asked[0]).toEqual(['addon', 'hardlink'])
      expect(await within(sheet).findByText('2 файла · 12,0 ГБ')).toBeInTheDocument()
      const a = within(sheet).getByText('Дюна').closest('li') as HTMLElement
      expect(within(a).getByText('Файл принадлежит расширению')).toBeInTheDocument()
      expect(within(a).getByText(/H\.264 · 1080p · 11,3 Мбит\/с/)).toBeInTheDocument()
      expect(within(a).getByText('9,0 ГБ')).toBeInTheDocument()
      const b = within(sheet).getByText(/Мир крошек · .*Серия/).closest('li') as HTMLElement
      expect(within(b).getByText('У файла есть жёсткие ссылки')).toBeInTheDocument()
      expect(within(b).getByText(/HEVC · 1080p/)).toBeInTheDocument()
    })

    it('says how a file that was tried before ended, and the group «Прочее» asks for the codes it holds', async () => {
      const asked: string[][] = []
      mount(
        () => suggestions({ skipped: { tried: 2, missing: 1, brand_new_code: 1 } }),
        undefined,
        undefined,
        undefined,
        (reasons) => {
          asked.push(reasons)
          return {
            files: [
              file({ fileId: 4, title: 'Вернули', reason: 'tried', detail: 'reverted' }),
              file({ fileId: 5, title: 'Отменили', reason: 'tried', detail: 'cancelled' }),
              file({ fileId: 7, title: 'Не прошёл проверку', reason: 'tried', detail: 'verify' }),
              file({ fileId: 8, title: 'Сбой кодировщика', reason: 'tried', detail: 'ffmpeg' }),
              file({ fileId: 9, title: 'Старая запись', reason: 'tried', detail: 'failed' }),
              file({ fileId: 6, title: 'Пропал', reason: 'missing', size: 0, codec: '', height: 0, bitrate: 0 }),
            ],
            total: 6,
            bytes: 10 * GB,
          }
        },
      )
      await userEvent.click(await screen.findByRole('button', { name: /Прочее/ }))
      const sheet = await screen.findByRole('dialog', { name: 'Прочее' })
      expect(await within(sheet).findByText('Раньше уже пробовали: оригинал возвращён')).toBeInTheDocument()
      expect(within(sheet).getByText('Раньше уже пробовали: отменено')).toBeInTheDocument()
      // a failed job says why it failed; an old row that only says "failed" does not blame the encoder
      expect(within(sheet).getByText('Раньше уже пробовали: результат не прошёл проверку')).toBeInTheDocument()
      expect(within(sheet).getByText('Раньше уже пробовали: кодировщик не справился')).toBeInTheDocument()
      expect(within(sheet).getByText('Раньше уже пробовали: задача не удалась')).toBeInTheDocument()
      expect(within(sheet).getByText('Файла нет на диске')).toBeInTheDocument()
      expect(asked[0]).toEqual(['brand_new_code', 'missing', 'tried'])
    })

    it('says when the list is cut to the biggest, shows a hundred at a time, and closes', async () => {
      const files = Array.from({ length: 130 }, (_, i) => file({ fileId: i + 1, title: `Файл ${i + 1}`, reason: 'conforms', size: (200 - i) * GB }))
      mount(() => suggestions({ skipped: { conforms: 130 } }), undefined, undefined, undefined, () => ({ files, total: 700, bytes: 900 * GB }))
      await userEvent.click(await screen.findByRole('button', { name: /Уже экономные/ }))
      const sheet = await screen.findByRole('dialog', { name: 'Уже экономные' })
      expect(await within(sheet).findByText('Файл 1')).toBeInTheDocument()
      // the footer counts the rows on the screen, not the ones the server sent
      expect(within(sheet).getByText('Показаны самые крупные: 100 из 700')).toBeInTheDocument()
      expect(within(sheet).queryByText('Файл 101')).toBeNull()
      await userEvent.click(within(sheet).getByRole('button', { name: 'Показать ещё' }))
      expect(within(sheet).getByText('Файл 130')).toBeInTheDocument()
      expect(within(sheet).getByText('Показаны самые крупные: 130 из 700')).toBeInTheDocument()
      await userEvent.click(within(sheet).getByRole('button', { name: /Закрыть/ }))
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    })

    it('says when the list could not be read, and tries again', async () => {
      let fail = true
      mount(
        () => suggestions({ skipped: { conforms: 1 } }),
        undefined,
        undefined,
        undefined,
        () => (fail ? json({ error: 'Что-то пошло не так' }, 500) : { files: [file({ title: 'Вернулся', reason: 'conforms' })], total: 1, bytes: GB }),
      )
      await userEvent.click(await screen.findByRole('button', { name: /Уже экономные/ }))
      const sheet = await screen.findByRole('dialog')
      expect(await within(sheet).findByRole('alert')).toHaveTextContent('Что-то пошло не так')
      fail = false
      await userEvent.click(within(sheet).getByRole('button', { name: 'Повторить' }))
      expect(await within(sheet).findByText('Вернулся')).toBeInTheDocument()
    })
  })
})
