// «Усиление диалогов» in the track menu: a switch under the audio tracks
// that restarts the session where it plays; absent when the server offers none.
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { DialogueState, MediaFile, PlayRequest } from '../../api/types'

vi.mock('hls.js', () => {
  class FakeHls {
    static Events = { ERROR: 'error' }
    static ErrorTypes = { NETWORK_ERROR: 'networkError' }
    static isSupported = () => true
    on() {}
    loadSource() {}
    attachMedia() {}
    destroy() {}
  }
  return { default: FakeHls }
})

import { VideoPlayer } from '../VideoPlayer'

beforeEach(() => {
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined)
  vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
  vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })))
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

async function open(answer: (body: PlayRequest) => DialogueState | undefined) {
  const start = vi.fn(async (_: MediaFile, body: PlayRequest) => ({
    mode: 'direct', url: '/api/stream/5', startSec: 0, durationMs: 60000, audioIndex: 1, dialogue: answer(body),
    audio: [{ index: 1, codec: 'aac', lang: 'eng', title: '', channels: 6, default: true }], subtitles: [],
  }))
  render(<VideoPlayer itemId={41} title="Миллиарды" parts={[{ id: 5, name: 'e1.mkv', durationMs: 60000 } as MediaFile]} startSec={0} onClose={() => {}} start={start as never} />)
  await waitFor(() => expect(start).toHaveBeenCalled())
  await userEvent.click(screen.getByRole('button', { name: 'Аудио и субтитры' }))
  return start
}

it('switches on and says while it is being prepared', async () => {
  const start = await open((b) => ({ on: b.enhanceDialogue === 'on', state: b.enhanceDialogue === 'on' ? 'preparing' : 'off' }))
  expect(start.mock.calls[0]![1].enhanceDialogue).toBe('auto')
  const row = await screen.findByRole('menuitemcheckbox', { name: /Усиление диалогов/ })
  expect(row).toHaveAttribute('aria-checked', 'false')
  await userEvent.click(row)
  await waitFor(() => expect(start.mock.calls.at(-1)![1].enhanceDialogue).toBe('on'))
  await userEvent.click(screen.getByRole('button', { name: 'Аудио и субтитры' }))
  const on = await screen.findByRole('menuitemcheckbox', { name: /Усиление диалогов/ })
  expect(on).toHaveAttribute('aria-checked', 'true')
  expect(on).toHaveTextContent('Готовится')
})

it('is absent when the track cannot be enhanced', async () => {
  await open(() => undefined)
  await screen.findByRole('menu', { name: 'Аудио и субтитры' })
  expect(screen.queryByText('Усиление диалогов')).toBeNull()
})
