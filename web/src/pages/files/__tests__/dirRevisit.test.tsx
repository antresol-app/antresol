// A folder nobody shows is read again when it is shown once more (files may
// have changed meanwhile), its old listing on screen until the answer.
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderHook, waitFor } from '@testing-library/react'
import { resetDirs, useDir, useDirs } from '../useDir'
import { entry, json, listing } from './harness'

afterEach(() => {
  vi.unstubAllGlobals()
  resetDirs()
})

function serve() {
  const names = ['a.mkv']
  const fetch = vi.fn(async () => json(listing('movies', '', names.map((n) => entry(n)))))
  vi.stubGlobal('fetch', fetch)
  return { fetch, names }
}

describe('folder listings', () => {
  it('a folder shown again is read again, the old listing meanwhile', async () => {
    const { fetch, names } = serve()
    const first = renderHook(() => useDir('movies', ''))
    await waitFor(() => expect(first.result.current.data?.entries).toHaveLength(1))
    first.unmount()
    await Promise.resolve() // the view has left
    names.push('b.mkv')

    const second = renderHook(() => useDir('movies', ''))
    expect(second.result.current.data?.entries).toHaveLength(1)
    await waitFor(() => expect(second.result.current.data?.entries).toHaveLength(2))
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('a folder that stays on screen while another row is opened is not read again', async () => {
    const { fetch } = serve()
    const view = renderHook(({ paths }) => useDirs('movies', paths), { initialProps: { paths: ['one'] } })
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1))
    await Promise.resolve()
    view.rerender({ paths: ['one', 'two'] })
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2))
    view.rerender({ paths: ['one'] })
    await new Promise((r) => setTimeout(r, 0))
    expect(fetch).toHaveBeenCalledTimes(2)
  })
})
