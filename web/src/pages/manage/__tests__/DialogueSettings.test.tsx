// «Настройки сервера → Обработка → Усиление диалогов»: the gains of both
// ways, saved at once; a refused save shows what the server holds.
import { afterEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { DIALOGUE_DEFAULTS } from '../../../api/dialogue'
import { DialogueSection } from '../DialogueSettings'
import { json, stubFetch } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

it('changes a gain and goes back to the defaults', async () => {
  let held = DIALOGUE_DEFAULTS
  const calls = stubFetch((c) => {
    if (c.path !== '/api/settings/dialogue') return undefined
    if (c.method === 'PUT') held = c.body as typeof held
    return json(held)
  })
  render(<DialogueSection />)
  await userEvent.click(await screen.findByRole('button', { name: /Звук 5.1 и 7.1: Речь/ }))
  await userEvent.click(await screen.findByRole('menuitemradio', { name: '+8 дБ' }))
  await waitFor(() => expect(held).toEqual({ ...DIALOGUE_DEFAULTS, surround: { speech: 8, other: -6 } }))
  await userEvent.click(screen.getByRole('button', { name: 'Вернуть исходные' }))
  await waitFor(() => expect(held).toEqual(DIALOGUE_DEFAULTS))
  expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(2)
})
