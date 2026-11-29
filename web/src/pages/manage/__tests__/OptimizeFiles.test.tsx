// «Управление → Файлы»: «Сжать…» on a title's row, and the ticked rows' bar
// «Сжать выбранные (N)»: both open the sheet for the titles' ids.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { StorageItem } from '../../../api/types'
import { Files } from '../Files'
import { GB, json, stubFetch } from './optimizeFixtures'

afterEach(() => vi.unstubAllGlobals())

const item = (id: number, title: string, p: Partial<StorageItem> = {}): StorageItem => ({
  id, kind: 'movie', title, poster: '', size: GB, files: 1, addedAt: '2024-01-01T00:00:00Z', lastWatched: null, trash: [{ root: 'movies', paths: [title] }], ...p,
})
const items = [item(11, 'Дюна'), item(12, 'Брат'), item(13, 'Группа крови', { kind: 'album', artist: 'Кино' }), item(14, 'Мастер и Маргарита', { kind: 'audiobook' })]

function mount() {
  const calls = stubFetch((c) => {
    if (c.path === '/api/stats/storage') return json({ items })
    if (c.path === '/api/files/usage') return json({ total: 0, used: 0, free: 0, categories: [] })
    if (c.path === '/api/admin/optimize/estimate') return json({ files: 2, bytes: 2 * GB, estBytes: GB, skipped: {} })
    if (c.path === '/api/admin/optimize/jobs') return json({ queued: 2 })
    return undefined
  })
  render(
    <MemoryRouter initialEntries={['/manage/files']}>
      <Files />
    </MemoryRouter>,
  )
  return calls
}

describe('«Сжать…» in «Файлы»', () => {
  it('a row opens the sheet for its title', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('button', { name: 'Сжать «Дюна»' }))
    expect(await screen.findByRole('dialog', { name: 'Сжать «Дюна»' })).toBeInTheDocument()
    await waitFor(() => expect(calls.find((c) => c.path.endsWith('/estimate'))?.body).toMatchObject({ scope: { itemIds: [11] }, params: { kind: 'video' } }))
  })

  it('an audiobook has nothing to compress: no box, no button', async () => {
    mount()
    await screen.findByText('Мастер и Маргарита')
    expect(screen.queryByRole('button', { name: 'Сжать «Мастер и Маргарита»' })).toBeNull()
    expect(screen.queryByRole('checkbox', { name: 'Выбрать «Мастер и Маргарита»' })).toBeNull()
  })

  it('ticked rows open one sheet with all their ids', async () => {
    const calls = mount()
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Выбрать «Дюна»' }))
    expect(screen.getByRole('button', { name: 'Сжать выбранные (1)' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать «Брат»' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать «Группа крови»' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сжать выбранные (3)' }))
    const sheet = await screen.findByRole('dialog', { name: 'Сжать 3 названия' })
    await waitFor(() => expect(calls.filter((c) => c.path.endsWith('/estimate')).at(-1)?.body).toMatchObject({ scope: { itemIds: [11, 12, 13] } }))
    await userEvent.click(within(sheet).getByRole('button', { name: 'Сжать' }))
    expect(await screen.findByText('В очередь на сжатие поставлено 2 файла')).toBeInTheDocument()
    // the ticks go with the queue
    expect(screen.queryByRole('button', { name: /Сжать выбранные/ })).toBeNull()
  })
})
