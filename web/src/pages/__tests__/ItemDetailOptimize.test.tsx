// «Сжать…» and «Вернуть оригинал» in «Ещё» of a library item's page: admins
// only; «Вернуть оригинал» only while the newest job of a file can be undone.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router'
import type { ItemDetail as Detail } from '../../api/types'
import type { OptimizeJob } from '../../api/optimize'
import { session } from '../../state/session'
import { ItemDetail } from '../ItemDetail'
import { GB, job, json, stubFetch } from '../manage/__tests__/optimizeFixtures'

const adult = { id: 2, name: 'Мама', avatar: 'grad-3', hasPassword: false, isAdmin: false, isKid: false, maxRating: null }
const admin = { ...adult, id: 1, name: 'Папа', isAdmin: true }

const movie = {
  id: 9, kind: 'movie', title: 'Дюна', subtitle: '', poster: '', backdrop: '', logo: '', progress: 0, onServer: true,
  overview: '', genres: [], cast: [], seasons: [], files: [{ id: 5, name: 'dune.mkv', size: GB, audio: [], subs: [] }],
  inWatchlist: false, actions: { play: true, toServer: false, toDevice: false, watchNow: false },
} as unknown as Detail

async function open(user: { id: number }, jobs: OptimizeJob[]) {
  const calls = stubFetch((c) => {
    if (c.path.endsWith('/api/login')) return json(user)
    if (c.path.startsWith('/api/admin/optimize/jobs') && c.method === 'GET') return json({ jobs, totals: { freed: 0, pendingOriginals: 0, pendingSaving: 0, nextPurge: null, queued: 0 } })
    if (c.path.endsWith('/revert')) return new Response(null, { status: 204 })
    if (c.path.endsWith('/estimate')) return json({ files: 1, bytes: GB, estBytes: GB / 2, skipped: {} })
    if (c.path.startsWith('/api/items/9')) return json(movie)
    return undefined
  })
  await session.login(user.id)
  render(
    <MemoryRouter initialEntries={['/item/9']}>
      <Routes>
        <Route path="/item/:id" element={<ItemDetail />} />
      </Routes>
    </MemoryRouter>,
  )
  await screen.findByRole('heading', { name: 'Дюна' })
  return calls
}

const more = () => userEvent.click(screen.getByRole('button', { name: 'Ещё' }))

describe('the optimizer on an item page', () => {
  beforeEach(() => session.reset())
  afterEach(() => {
    vi.unstubAllGlobals()
    session.reset()
  })

  it('«Вернуть оригинал» is there only when the file has an undoable job', async () => {
    const calls = await open(admin, [job({ canRevert: true })])
    await waitFor(() => expect(calls.some((c) => c.path === '/api/admin/optimize/jobs?fileIds=5')).toBe(true))
    await more()
    expect(await screen.findByRole('menuitem', { name: 'Вернуть оригинал' })).toBeInTheDocument()
    expect(screen.getByRole('menuitem', { name: 'Сжать…' })).toBeInTheDocument()
  })

  it('no undoable job, no «Вернуть оригинал»; an older job does not count when the newest is not undoable', async () => {
    await open(admin, [job({ id: 3, state: 'reverted', canRevert: false }), job({ id: 2, canRevert: true })])
    await more()
    expect(await screen.findByRole('menuitem', { name: 'Сжать…' })).toBeInTheDocument()
    expect(screen.queryByRole('menuitem', { name: 'Вернуть оригинал' })).toBeNull()
  })

  it('«Вернуть оригинал» undoes the job', async () => {
    const calls = await open(admin, [job({ id: 4, canRevert: true })])
    await more()
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Вернуть оригинал' }))
    await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.path === '/api/admin/optimize/jobs/4/revert')).toBe(true))
  })

  it('«Сжать…» opens the sheet for the title’s files', async () => {
    const calls = await open(admin, [])
    await more()
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Сжать…' }))
    expect(await screen.findByRole('dialog', { name: 'Сжать «Дюна»' })).toBeInTheDocument()
    await waitFor(() => expect(calls.find((c) => c.path.endsWith('/estimate'))?.body).toMatchObject({ scope: { fileIds: [5] } }))
  })

  it('other profiles get neither, and no jobs are asked', async () => {
    const calls = await open(adult, [job()])
    await more()
    await screen.findByRole('menuitem', { name: /Отметить/ })
    expect(screen.queryByRole('menuitem', { name: 'Сжать…' })).toBeNull()
    expect(screen.queryByRole('menuitem', { name: 'Вернуть оригинал' })).toBeNull()
    expect(calls.some((c) => c.path.includes('/optimize/'))).toBe(false)
  })
})
