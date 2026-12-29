import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { Settings as Values } from '../../../api/types'
import { renderSettings } from './settingsHarness'

const base: Values = {
  quality: 1080, voice: 'dub', remoteQuality: '1080',
  remoteMusic: 'high', autoSubtitles: true, subtitleLangs: ['ru', 'en'], subtitlesAvailable: false,
}
const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

function stub(v: Values) {
  const puts: Values[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.endsWith('/api/settings') && init?.method === 'PUT') {
        const body = JSON.parse(String(init.body)) as Values
        puts.push(body)
        return json({ ...body, subtitlesAvailable: v.subtitlesAvailable })
      }
      if (url.endsWith('/api/settings')) return json(v)
      if (url.endsWith('/api/settings/transcoding')) return json({ error: 'нет' }, 500)
      if (url.endsWith('/api/settings/optimize')) return json({ error: 'нет' }, 500)
      if (url.endsWith('/api/admin/voclean')) return json({ done: 0, queued: 0, failed: 0, notEligible: 0, backfill: false })
      if (url.endsWith('/api/library/status')) return json({ running: false, queued: false, movies: 0, episodes: 0 })
      return json({})
    }),
  )
  return puts
}

describe('Настройки: музыка и субтитры', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('«Музыка вне дома» is saved; without a key the subtitles switch is off and says why', async () => {
    const puts = stub(base)
    const { go } = renderSettings('music')
    const music = await screen.findByRole('radiogroup', { name: 'Музыка вне дома' })
    expect(within(music).getByRole('radio', { name: 'Высокое' })).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(within(music).getByRole('radio', { name: 'Экономно' }))
    await waitFor(() => expect(puts.at(-1)?.remoteMusic).toBe('low'))

    go('subtitles')
    const auto = screen.getByRole('switch', { name: 'Искать субтитры автоматически' })
    expect(auto).toBeDisabled()
    expect(screen.getByText('Нужен ключ OpenSubtitles в настройках сервера')).toBeInTheDocument()
    // the languages stay visible, in Russian: a pop-up that lists them
    expect(screen.getByRole('button', { name: 'Языки субтитров: Русский, Английский' })).toBeInTheDocument()
  })

  it('«Мои языки»: added, reordered and removed; subtitles keep only them, in their order', async () => {
    const puts = stub({ ...base, subtitlesAvailable: true, languages: ['ru', 'en'] })
    // «Мои языки» are part of «Просмотр» (how the library is watched)
    const { go } = renderSettings('watching')
    const mine = await screen.findByRole('list', { name: 'Мои языки' })
    expect(within(mine).getAllByRole('listitem').map((li) => li.dataset.value)).toEqual(['ru', 'en'])
    await userEvent.click(screen.getByRole('button', { name: 'Добавить язык' }))
    await userEvent.click(screen.getByRole('menuitem', { name: 'Японский' }))
    await waitFor(() => expect(puts.at(-1)?.languages).toEqual(['ru', 'en', 'ja']))
    // only the chosen languages are offered for subtitles
    go('subtitles')
    await userEvent.click(screen.getByRole('button', { name: 'Языки субтитров: Русский, Английский' }))
    expect(screen.getAllByRole('menuitemcheckbox').map((i) => i.textContent)).toEqual(['Русский', 'Английский', 'Японский'])
    await userEvent.keyboard('{Escape}')
    go('watching')
    // reordered by the handle: English becomes the main language
    screen.getByRole('button', { name: 'Переместить: Английский' }).focus()
    await userEvent.keyboard('{ArrowUp}')
    await waitFor(() => expect(puts.at(-1)?.languages).toEqual(['en', 'ru', 'ja']))
    // without Russian: subtitles lose it
    await userEvent.click(screen.getByRole('button', { name: 'Убрать: Русский' }))
    await waitFor(() => expect(puts.at(-1)).toMatchObject({ languages: ['en', 'ja'], subtitleLangs: ['en'] }))
    expect(within(screen.getByRole('list', { name: 'Мои языки' })).getAllByRole('listitem').map((li) => li.dataset.value)).toEqual(['en', 'ja'])
  })

  it('«Кадры для перемотки»: on when the server says nothing, saved when turned off', async () => {
    const puts = stub(base)
    // the preview frames are made by the server: «Обработка»
    renderSettings('processing')
    const sw = await screen.findByRole('switch', { name: 'Кадры для перемотки' })
    expect(sw).toBeChecked()
    await userEvent.click(sw)
    await waitFor(() => expect(puts.at(-1)?.trickplay).toBe(false))
    // off: no space to choose
    expect(screen.queryByRole('radiogroup', { name: 'Место' })).not.toBeInTheDocument()
  })

  it('«Место» of the previews: 10 ГБ by default, saved when changed', async () => {
    const puts = stub(base)
    renderSettings('processing')
    const space = await screen.findByRole('radiogroup', { name: 'Место' })
    expect(within(space).getByRole('radio', { name: '10 ГБ' })).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(within(space).getByRole('radio', { name: '20 ГБ' }))
    await waitFor(() => expect(puts.at(-1)?.trickplayBudgetGB).toBe(20))
  })

  it('subtitle languages: at least one stays on', async () => {
    const puts = stub({ ...base, subtitlesAvailable: true })
    renderSettings('subtitles')
    const auto = await screen.findByRole('switch', { name: 'Искать субтитры автоматически' })
    expect(auto).toBeEnabled()
    await userEvent.click(screen.getByRole('button', { name: 'Языки субтитров: Русский, Английский' }))
    await userEvent.click(screen.getByRole('menuitemcheckbox', { name: 'Английский' }))
    await waitFor(() => expect(puts.at(-1)?.subtitleLangs).toEqual(['ru']))
    expect(screen.getByRole('menuitemcheckbox', { name: 'Русский' })).toHaveAttribute('aria-disabled', 'true')
  })
})

describe('Настройки сервера: the groups', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('are screens of their own (rows of «Управление»); the old list and an unknown group land on the first group', async () => {
    stub({ ...base, languages: ['ru', 'en'] })
    const { go } = renderSettings()
    expect(await screen.findByRole('heading', { name: 'Медиатека', level: 2 })).toBeInTheDocument()
    go('nope' as never)
    expect(await screen.findByRole('heading', { name: 'Медиатека', level: 2 })).toBeInTheDocument()
    // the library is what it holds: no languages, no processing
    expect(screen.queryByRole('list', { name: 'Мои языки' })).toBeNull()
    expect(screen.queryByText('Очищенные озвучки')).toBeNull()
    go('watching')
    expect(await screen.findByText('Любимые озвучки')).toBeInTheDocument()
    expect(screen.getByRole('list', { name: 'Мои языки' })).toBeInTheDocument()
    expect(screen.queryByRole('switch', { name: /онлайн/i })).toBeNull()
    // «Перекодирование» became a page of «Обработка»
    go('transcoding' as never)
    expect(await screen.findByRole('heading', { name: 'Перекодирование', level: 2 })).toBeInTheDocument()
    // «Обработка»: the preview frames' switch and the links to the short pages
    go('processing')
    expect(await screen.findByRole('switch', { name: 'Кадры для перемотки' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /^Перекодирование/ })).toHaveAttribute('href', '/manage/settings/processing/transcoding')
    expect(screen.getByRole('link', { name: /^Сжатие медиатеки/ })).toHaveAttribute('href', '/manage/settings/processing/compression')
    expect(screen.getByRole('link', { name: /^Очищенные озвучки/ })).toHaveAttribute('href', '/manage/settings/processing/cleaning')
  })
})

describe('Настройки сервера: язык описаний', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('is the server\'s: no interface language (that is the profile\'s)', async () => {
    stub(base)
    renderSettings('library')
    expect(await screen.findByRole('heading', { name: 'Медиатека', level: 2 })).toBeInTheDocument()
    expect(screen.queryByRole('radiogroup', { name: 'Язык интерфейса' })).not.toBeInTheDocument()
    expect(screen.queryByText('Язык интерфейса')).not.toBeInTheDocument()
  })

  it('«Язык описаний медиатеки» shows only when the server has it and saves metadataLanguage', async () => {
    stub(base)
    const { unmount } = renderSettings('library')
    await screen.findByText('Пересканировать медиатеку')
    expect(screen.queryByRole('radiogroup', { name: 'Язык описаний медиатеки' })).not.toBeInTheDocument()
    unmount()
    vi.unstubAllGlobals()

    const puts = stub({ ...base, metadataLanguage: 'ru' })
    renderSettings('library')
    const meta = await screen.findByRole('radiogroup', { name: 'Язык описаний медиатеки' })
    expect(within(meta).getByRole('radio', { name: 'Русский' })).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(within(meta).getByRole('radio', { name: 'English' }))
    await waitFor(() => expect(puts.at(-1)?.metadataLanguage).toBe('en'))
  })
})

describe('Настройки: любимые озвучки', () => {
  afterEach(async () => {
    vi.unstubAllGlobals()
    const { setLanguagePref } = await import('../../../i18n')
    setLanguagePref('ru')
  })

  it.runIf(__LIBRARY_EDITION__)('core build: «Любимые озвучки» в «Просмотр», без настроек загрузок', async () => {
    stub({ ...base, languages: ['ru', 'en'] })
    renderSettings('watching')
    expect(await screen.findByText('Любимые озвучки')).toBeInTheDocument()
    expect(screen.getByText('Пока ни одной.')).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/[Рр]аздач/)
  })
})

// RescanLink: the empty pages of the core build land on the last row of the page.
describe('Настройки: /manage/settings/library#rescan', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    window.location.hash = ''
    delete (Element.prototype as { scrollIntoView?: unknown }).scrollIntoView
  })

  it('scrolls to the rescan row, and not without the hash', async () => {
    const scroll = vi.fn()
    Element.prototype.scrollIntoView = scroll
    stub(base)
    const first = renderSettings('library')
    await screen.findByText('Пересканировать медиатеку')
    expect(scroll).not.toHaveBeenCalled()
    first.unmount()

    window.location.hash = '#rescan'
    renderSettings('library')
    await screen.findByText('Пересканировать медиатеку')
    // a passive effect: it may run just after the row is in the document
    await waitFor(() => expect(scroll).toHaveBeenCalledOnce())
    expect(scroll.mock.contexts[0]).toHaveTextContent('Пересканировать медиатеку')
  })
})

describe('Настройки: пересканирование, уже идущее', () => {
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('is followed until it ends, though the page did not start it', async () => {
    stub(base)
    const plain = vi.mocked(fetch).getMockImplementation()!
    let asked = 0
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input).endsWith('/api/library/status') ? new Response(JSON.stringify({ running: asked++ === 0, queued: false })) : plain(input, init),
    )
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    renderSettings('library')
    const row = await screen.findByRole('button', { name: /Пересканировать медиатеку/ })
    await waitFor(() => expect(row).toBeDisabled())
    await act(() => vi.advanceTimersByTimeAsync(1600))
    await waitFor(() => expect(row).toBeEnabled())
  })
})

// «Почта и уведомления»: one row like the others — its address as the value;
// the steps and the SMTP fields live in the sheet it opens.
describe('Настройки: отправка на Kindle', () => {
  afterEach(() => vi.unstubAllGlobals())
  const mail = { host: 'smtp.gmail.com', port: 587, username: 'me@example.com', from: 'me@example.com' }

  it('a set-up mailbox: one row with its address, no fields on the page', async () => {
    stub({ ...base, mail, mailPasswordSet: true })
    renderSettings('kindle')
    expect(await screen.findByText('me@example.com')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /^Почта для отправки/ })).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: 'Сервер SMTP' })).toBeNull()
    expect(screen.queryByText(/Создайте пароль для отправки/)).toBeNull()
  })

  it('not set up: says so', async () => {
    stub(base)
    renderSettings('kindle')
    expect(await screen.findByText('Не задан')).toBeInTheDocument()
  })

  it('the row opens the steps and the fields; a field saves when left; «Готово» closes', async () => {
    const puts = stub({ ...base, mail, mailPasswordSet: true })
    renderSettings('kindle')
    await userEvent.click(await screen.findByRole('button', { name: /^Почта для отправки/ }))
    const sheet = screen.getByRole('dialog', { name: 'Почта для отправки' })
    // the fields first, the steps on demand
    expect(within(sheet).queryByText(/Создайте пароль для отправки/)).toBeNull()
    await userEvent.click(within(sheet).getByRole('button', { name: 'Как настроить' }))
    expect(within(sheet).getByText(/Создайте пароль для отправки/)).toBeInTheDocument()
    // the kept password does not follow to another server
    expect(within(sheet).getByText('Для другого почтового сервера введите пароль заново.')).toBeInTheDocument()
    const host = within(sheet).getByRole('textbox', { name: 'Сервер SMTP' })
    await userEvent.clear(host)
    await userEvent.type(host, 'smtp.example.org')
    await userEvent.click(within(sheet).getByRole('textbox', { name: 'Логин' }))
    await waitFor(() => expect(puts.at(-1)?.mail?.host).toBe('smtp.example.org'))
    await userEvent.click(within(sheet).getByRole('button', { name: 'Готово' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(await screen.findByText('me@example.com')).toBeInTheDocument()
  })

  it('Enter in a field saves it and closes the sheet', async () => {
    const puts = stub({ ...base, mail, mailPasswordSet: true })
    renderSettings('kindle')
    await userEvent.click(await screen.findByRole('button', { name: /^Почта для отправки/ }))
    const from = within(screen.getByRole('dialog', { name: 'Почта для отправки' })).getByRole('textbox', { name: 'Адрес отправителя' })
    await userEvent.clear(from)
    await userEvent.type(from, 'books@example.com{Enter}')
    await waitFor(() => expect(puts.at(-1)?.mail?.from).toBe('books@example.com'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })
})
