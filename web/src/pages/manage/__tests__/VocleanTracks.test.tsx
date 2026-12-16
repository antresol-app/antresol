// «Неподходящие дорожки»: the tracks not cleaned grouped by reason (the
// failed first, with the error and «Повторить»), the reasons in words in
// both languages, and the empty state.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import userEvent from '@testing-library/user-event'
import type { VocleanTrack } from '../../../api/types'
import { setLanguagePref, translate } from '../../../i18n'
import en from '../../../i18n/en/manageSettings'
import ru from '../../../i18n/ru/manageSettings'
import { groupByReason, trackLine, VocleanTracks } from '../VocleanTracks'

const json = (b: unknown, status = 200) => new Response(JSON.stringify(b), { status, headers: { 'Content-Type': 'application/json' } })

const track = (patch: Partial<VocleanTrack>): VocleanTrack => ({
  fileId: 1,
  voIndex: 1,
  state: 'not_eligible',
  reason: 'dub',
  kind: 'movie',
  title: 'Фильм',
  path: '/media/Фильм.mkv',
  lang: 'rus',
  trackTitle: '',
  studio: '',
  codec: 'ac3',
  channels: 6,
  origLang: 'eng',
  origChannels: 6,
  fails: 0,
  ...patch,
})

const TRACKS: VocleanTrack[] = [
  track({ fileId: 4, state: 'failed', reason: 'failed', title: 'Брат', path: '/media/Брат.mkv', studio: 'LostFilm', codec: 'eac3', detail: 'ffmpeg: exit status 1: Invalid data found when processing input', fails: 2, retryAt: '2099-01-01T10:00:00Z' }),
  track({ fileId: 5, state: 'failed', reason: 'failed', title: 'Брат 2', fails: 5 }),
  track({ fileId: 6, reason: 'mono', channels: 1, title: 'Пилот', show: 'Тьма', season: 2, episode: 6, path: '/tv/Dark.S02E06.mkv' }),
  track({ fileId: 7, reason: 'dub', title: 'Аватар' }),
  track({ fileId: 8, reason: 'dub', title: 'Матрица', voIndex: 3 }),
]

function stub(tracks: VocleanTrack[]) {
  const calls: { method: string; path: string }[] = []
  let list = tracks
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), 'http://x').pathname
      const method = init?.method ?? 'GET'
      calls.push({ method, path })
      if (method === 'GET') return json({ tracks: list })
      if (path.endsWith('/retry-failed')) {
        const n = list.filter((t) => t.state === 'failed').length
        list = list.filter((t) => t.state !== 'failed')
        return json({ retried: n })
      }
      const [, , , , , file, vo] = path.split('/')
      list = list.filter((t) => !(t.fileId === Number(file) && t.voIndex === Number(vo)))
      return new Response(null, { status: 204 })
    }),
  )
  return calls
}

const page = () =>
  render(
    <MemoryRouter initialEntries={['/manage/settings/processing/voclean']}>
      <VocleanTracks />
    </MemoryRouter>,
  )

afterEach(() => vi.unstubAllGlobals())

describe('the reasons', () => {
  it('has a title and a hint for every reason, in both languages', () => {
    const reasons = ['failed', 'layouts_differ', 'stereo', 'mono', 'layout', 'too_short', 'silent', 'another_cut', 'not_laid_over', 'no_voices', 'drifts', 'no_dialogue', 'dub', 'interleaved', 'other']
    for (const r of reasons) {
      for (const cat of [ru, en] as unknown as Record<string, unknown>[]) {
        expect(cat[`settings.voclean.reason.${r}`], r).toBeTruthy()
        expect(cat[`settings.voclean.reason.${r}.hint`], r).toBeTruthy()
      }
    }
    expect(translate('ru', 'settings.voclean.reason.mono')).toBe('Озвучка в моно')
    expect(translate('en', 'settings.voclean.reason.mono')).toBe('Mono Voice-Over')
  })

  it('puts the failed first, then the most common reason', () => {
    expect(groupByReason(TRACKS).map((g) => [g.reason, g.tracks.length])).toEqual([
      ['failed', 2],
      ['dub', 2],
      ['mono', 1],
    ])
  })

  it('names the track by its language, studio, codec and layout', () => {
    expect(trackLine(TRACKS[0]!, ((k: string, v?: Record<string, unknown>) => translate('ru', k as never, v as never)) as never)).toBe('Русский · LostFilm · EAC3 · 5.1')
  })
})

describe('«Неподходящие дорожки»', () => {
  it('lists the tracks grouped by reason, with the count per group', async () => {
    stub(TRACKS)
    page()
    expect(await screen.findByRole('heading', { name: 'Ошибка обработки · 2' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Дубляж · 2' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Озвучка в моно · 1' })).toBeInTheDocument()
    expect(screen.getByText(/В моно нет центрального канала/)).toBeInTheDocument()
    // the episode by its show and numbers; the file by its name
    const ep = screen.getByText(/^Тьма · /).closest('li')!
    expect(ep).toHaveTextContent('Dark.S02E06.mkv')
    expect(ep).toHaveTextContent('Моно')
    // a failure: its error, the tries; no «Повторить» on a not eligible track
    const failed = screen.getByText('Брат').closest('li')!
    expect(failed).toHaveTextContent('ffmpeg: exit status 1')
    expect(failed).toHaveTextContent(/Попыток: 2 · следующая/)
    expect(screen.getByText('Брат 2').closest('li')).toHaveTextContent('Попыток: 5 · больше не повторяется сама')
    expect(screen.getByText('Брат 2').closest('li')).toHaveTextContent('Текст ошибки не сохранился')
    expect(within(ep).queryByRole('button', { name: 'Повторить' })).toBeNull()
  })

  it('retries one failed track', async () => {
    const calls = stub(TRACKS)
    page()
    const failed = (await screen.findByText('Брат')).closest('li')!
    await userEvent.click(within(failed).getByRole('button', { name: 'Повторить' }))
    await waitFor(() => expect(calls).toContainEqual({ method: 'POST', path: '/api/admin/voclean/tracks/4/1/retry' }))
    await waitFor(() => expect(screen.queryByText('Брат')).toBeNull())
    expect(screen.getByRole('status')).toHaveTextContent('Поставлено в очередь: 1')
  })

  it('retries all the failed tracks', async () => {
    const calls = stub(TRACKS)
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Повторить все' }))
    await waitFor(() => expect(calls).toContainEqual({ method: 'POST', path: '/api/admin/voclean/retry-failed' }))
    await waitFor(() => expect(screen.queryByRole('heading', { name: /Ошибка обработки/ })).toBeNull())
    expect(screen.getByRole('heading', { name: 'Дубляж · 2' })).toBeInTheDocument()
  })

  it('says so when every track is eligible', async () => {
    stub([])
    page()
    expect(await screen.findByRole('heading', { name: 'Все дорожки подходят' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Повторить все' })).toBeNull()
  })

  it('speaks English', async () => {
    setLanguagePref('en')
    try {
      stub(TRACKS)
      page()
      expect(await screen.findByRole('heading', { name: 'Processing Failed · 2' })).toBeInTheDocument()
      expect(screen.getByRole('heading', { name: 'Dub · 2' })).toBeInTheDocument()
      expect(screen.getByText(/full dub, not a voice-over/)).toBeInTheDocument()
      expect(screen.getAllByRole('button', { name: 'Try Again' })).toHaveLength(2)
    } finally {
      setLanguagePref('ru')
    }
  })
})
