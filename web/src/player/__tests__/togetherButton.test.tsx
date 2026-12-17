// The player's «Смотреть вместе» button is there only where the voice service answers. A server without it, or a
// voice service that does not answer, shows nothing new: not to an ordinary profile, not to an administrator
// either (the setup is in the server's settings, TogetherSettings).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import type { MediaFile, TogetherConfig } from '../../api/types'
import { resetTogetherConfig } from '../../together/access'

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

const json = (b: unknown) => new Response(JSON.stringify(b), { status: 200, headers: { 'Content-Type': 'application/json' } })
const admin = { block: 'together-voice: ...', reason: 'Голосовой сервис выключен' }

describe('VideoPlayer: the Watch Together button', () => {
  beforeEach(() => {
    resetTogetherConfig()
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockImplementation(async () => {})
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
  })
  afterEach(() => {
    resetTogetherConfig()
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  async function mount(config: TogetherConfig) {
    const asked = vi.fn()
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input)
        if (url.endsWith('/api/me/together/config')) {
          asked()
          return json(config)
        }
        return json({})
      }),
    )
    const start = vi.fn(async () => ({ mode: 'direct', url: '/api/stream/5', startSec: 0, durationMs: 3_600_000, audioIndex: 0, audio: [], subtitles: [] }))
    render(
      <VideoPlayer
        itemId={9}
        title="Дюна"
        parts={[{ id: 5, name: 'dune.mkv', durationMs: 3_600_000 } as MediaFile]}
        startSec={0}
        onClose={() => {}}
        start={start as never}
        together={{ goToItem: () => {} }}
      />,
    )
    await waitFor(() => expect(asked).toHaveBeenCalled())
    // the answer is in
    await new Promise((r) => setTimeout(r, 20))
  }

  it('isThereWhenTheVoiceServiceAnswers', async () => {
    await mount({ available: true })
    expect(await screen.findByRole('button', { name: 'Смотреть вместе' })).toBeInTheDocument()
  })

  it('isNotThereForAnAdministratorWhileTheVoiceServiceIsNotSetUp', async () => {
    await mount({ available: false, admin })
    expect(screen.queryByRole('button', { name: 'Смотреть вместе' })).toBeNull()
  })

  it('isNotThereWhileTheVoiceServiceDoesNotAnswer', async () => {
    await mount({ available: false, admin: { ...admin, reason: 'Голосовой сервис не отвечает' } })
    expect(screen.queryByRole('button', { name: 'Смотреть вместе' })).toBeNull()
  })

  it('isNotThereForAProfileOfAServerWithoutIt', async () => {
    await mount({ available: false })
    expect(screen.queryByRole('button', { name: 'Смотреть вместе' })).toBeNull()
  })
})
