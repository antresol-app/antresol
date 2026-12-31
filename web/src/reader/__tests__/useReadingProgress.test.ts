import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'

const saveReading = vi.fn((..._a: unknown[]): Promise<unknown> => Promise.resolve())
const getProgress = vi.fn((..._a: unknown[]): Promise<unknown> => Promise.resolve())
vi.mock('../../api/client', async (orig) => ({
  ...(await orig<typeof import('../../api/client')>()),
  saveReading: (...a: unknown[]) => saveReading(...a),
  getProgress: (...a: unknown[]) => getProgress(...a),
}))

import type { ItemProgress } from '../../api/types'
import { useReadingProgress, type ReadingPosition } from '../useReadingProgress'

beforeEach(() => {
  vi.useFakeTimers()
  saveReading.mockClear()
})
afterEach(() => vi.useRealTimers())

describe('useReadingProgress', () => {
  it('debounces and flushes on pagehide with keepalive', () => {
    const { rerender, unmount } = renderHook(({ pos }: { pos: ReadingPosition | null }) => useReadingProgress(7, pos), {
      initialProps: { pos: null as ReadingPosition | null },
    })
    rerender({ pos: { locator: 'epubcfi(/6/2!/4/2)', fraction: 0.01 } })
    vi.advanceTimersByTime(1000)
    rerender({ pos: { locator: 'epubcfi(/6/4!/4/2)', fraction: 0.1 } })
    vi.advanceTimersByTime(1999)
    expect(saveReading).not.toHaveBeenCalled()
    vi.advanceTimersByTime(1)
    expect(saveReading).toHaveBeenCalledTimes(1)
    expect(saveReading).toHaveBeenLastCalledWith(7, 'epubcfi(/6/4!/4/2)', 0.1, false)

    // nothing new: no save on pagehide
    window.dispatchEvent(new Event('pagehide'))
    expect(saveReading).toHaveBeenCalledTimes(1)

    rerender({ pos: { locator: 'epubcfi(/6/6!/4/2)', fraction: 0.34 } })
    window.dispatchEvent(new Event('pagehide'))
    expect(saveReading).toHaveBeenCalledTimes(2)
    expect(saveReading).toHaveBeenLastCalledWith(7, 'epubcfi(/6/6!/4/2)', 0.34, true)
    // the debounce timer was cancelled by the flush
    vi.advanceTimersByTime(5000)
    expect(saveReading).toHaveBeenCalledTimes(2)

    rerender({ pos: { locator: 'epubcfi(/6/8!/4/2)', fraction: 0.4 } })
    unmount()
    expect(saveReading).toHaveBeenCalledTimes(3)
    expect(saveReading).toHaveBeenLastCalledWith(7, 'epubcfi(/6/8!/4/2)', 0.4, true)
  })

  it('saves on visibilitychange to hidden', () => {
    const { rerender } = renderHook(({ pos }: { pos: ReadingPosition | null }) => useReadingProgress(3, pos), {
      initialProps: { pos: { locator: 'page:2', fraction: 0.5 } as ReadingPosition | null },
    })
    rerender({ pos: { locator: 'page:3', fraction: 0.75 } })
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
    document.dispatchEvent(new Event('visibilitychange'))
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    expect(saveReading).toHaveBeenLastCalledWith(3, 'page:3', 0.75, true)
  })
})

describe('useReadingProgress, round 1', () => {
  it('does not save the position the book was opened at', () => {
    const initial = { locator: 'epubcfi(/6/4!/4/2)', fraction: 0.3 }
    const { rerender, unmount } = renderHook(({ pos }: { pos: ReadingPosition | null }) => useReadingProgress(9, pos, initial), {
      initialProps: { pos: initial as ReadingPosition | null },
    })
    vi.advanceTimersByTime(5000)
    window.dispatchEvent(new Event('pagehide'))
    expect(saveReading).not.toHaveBeenCalled()
    rerender({ pos: { locator: 'epubcfi(/6/6!/4/2)', fraction: 0.4 } })
    unmount()
    expect(saveReading).toHaveBeenCalledWith(9, 'epubcfi(/6/6!/4/2)', 0.4, true)
  })

  it('reports failed saves after two attempts and clears on success', async () => {
    const { ApiError } = await import('../../api/client')
    saveReading.mockImplementation(() => Promise.reject(new ApiError(500, 'x')))
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const { result, rerender } = renderHook(({ pos }: { pos: ReadingPosition | null }) => useReadingProgress(4, pos), {
      initialProps: { pos: { locator: 'page:2', fraction: 0.1 } as ReadingPosition | null },
    })
    await act(() => vi.advanceTimersByTimeAsync(2000))
    expect(result.current.error).toBeNull()
    rerender({ pos: { locator: 'page:3', fraction: 0.2 } })
    await act(() => vi.advanceTimersByTimeAsync(2000))
    expect(result.current.error).toBe('Позиция не сохранена')
    expect(warn).toHaveBeenCalled()
    saveReading.mockImplementation(() => Promise.reject(new ApiError(0, 'offline')))
    rerender({ pos: { locator: 'page:4', fraction: 0.3 } })
    await act(() => vi.advanceTimersByTimeAsync(2000))
    expect(result.current.error).toBe('Позиция не сохранена — нет связи')
    saveReading.mockImplementation(() => Promise.resolve())
    rerender({ pos: { locator: 'page:5', fraction: 0.4 } })
    await act(() => vi.advanceTimersByTimeAsync(2000))
    expect(result.current.error).toBeNull()
  })

  it('saves nothing while a jump to another profile’s place is held, and the page read on to after it', () => {
    const { result, rerender, unmount } = renderHook(({ pos }: { pos: ReadingPosition | null }) => useReadingProgress(4, pos), {
      initialProps: { pos: { locator: 'page:12', fraction: 0.3 } as ReadingPosition | null },
    })
    vi.advanceTimersByTime(2000)
    expect(saveReading).toHaveBeenLastCalledWith(4, 'page:12', 0.3, false)
    saveReading.mockClear()

    // Мама's page 30: only looked at
    act(() => result.current.hold(true))
    rerender({ pos: { locator: 'page:30', fraction: 0.75 } })
    vi.advanceTimersByTime(5000)
    window.dispatchEvent(new Event('pagehide'))
    expect(saveReading).not.toHaveBeenCalled()

    // the reader turns the page there: from now on it is where this profile reads
    act(() => result.current.hold(false))
    rerender({ pos: { locator: 'page:31', fraction: 0.775 } })
    vi.advanceTimersByTime(2000)
    expect(saveReading).toHaveBeenCalledTimes(1)
    expect(saveReading).toHaveBeenLastCalledWith(4, 'page:31', 0.775, false)

    // held again and closed there: the old place stays
    act(() => result.current.hold(true))
    rerender({ pos: { locator: 'page:2', fraction: 0.05 } })
    unmount()
    expect(saveReading).toHaveBeenCalledTimes(1)
  })
})

const ROOT = '2026-12-31T10:00:00.000Z'
const LATER = '2026-12-31T11:00:00.000Z'
const LAST = '2026-12-31T12:00:00.000Z'
const stored = (locator: string, updatedAt: string | null) => ({ locator, updatedAt, fraction: 0.5 }) as ItemProgress
const at = (page: number): ReadingPosition => ({ locator: `page:${page}`, fraction: page / 100 })
const queued = () => JSON.parse(localStorage.getItem('vault.pending-progress.v1') ?? '[]') as { locator: string; ifUpdatedAt?: string }[]
/** The (locator, condition) of every save so far. */
const sent = () => saveReading.mock.calls.map((c) => [c[1], c[5]])

describe('useReadingProgress: a place saved meanwhile elsewhere', () => {
  const opened = { ...at(10), updatedAt: ROOT }
  const open = (initial: (ReadingPosition & { updatedAt?: string }) | null = opened) =>
    renderHook(({ pos }: { pos: ReadingPosition | null }) => useReadingProgress(5, pos, initial), {
      initialProps: { pos: null as ReadingPosition | null },
    })
  const step = () => act(() => vi.advanceTimersByTimeAsync(2000))
  const conflict = async (locator: string, updatedAt: string) => {
    const { ApiError } = await import('../../api/client')
    return new ApiError(409, 'x', undefined, stored(locator, updatedAt))
  }

  beforeEach(async () => {
    const { session } = await import('../../state/session')
    // the queue keeps positions for a signed-in profile
    vi.spyOn(session, 'get').mockReturnValue({ ...session.get(), user: { id: 1 } as never })
    localStorage.clear()
    saveReading.mockReset()
    saveReading.mockImplementation((_id, locator) => Promise.resolve(stored(locator as string, LATER)))
  })

  it('saves under the time of the place it saw: first the opened one, then the answer’s', async () => {
    const { rerender } = open()
    rerender({ pos: at(11) })
    await step()
    rerender({ pos: at(12) })
    await step()
    expect(sent()).toEqual([['page:11', ROOT], ['page:12', LATER]])
  })

  it('says “nothing stored” for a book opened with no place', async () => {
    const { rerender } = open(null)
    rerender({ pos: at(2) })
    await step()
    expect(sent()).toEqual([['page:2', '']])
  })

  it('leaves another device’s newer place alone, and saves again only from the next move', async () => {
    saveReading.mockImplementationOnce(async () => Promise.reject(await conflict('page:80', LATER)))
    const { result, rerender } = open()
    rerender({ pos: at(11) })
    await step()
    window.dispatchEvent(new Event('pagehide'))
    await step()
    expect(sent()).toEqual([['page:11', ROOT]])
    expect(queued()).toEqual([]) // or the queue would send it over that place later
    expect(result.current.error).toBeNull()
    rerender({ pos: at(12) })
    await step()
    expect(sent()).toEqual([['page:11', ROOT], ['page:12', LATER]])
  })

  it('sends again when the place is the same and only its time changed', async () => {
    saveReading.mockImplementationOnce(async () => Promise.reject(await conflict('page:10', LAST)))
    const { rerender } = open()
    rerender({ pos: at(11) })
    await step()
    expect(sent()).toEqual([['page:11', ROOT], ['page:11', LAST]])
    expect(queued()).toEqual([])
  })

  it('takes a place it sent and heard nothing about for its own', async () => {
    const { ApiError } = await import('../../api/client')
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    saveReading.mockImplementationOnce(() => Promise.reject(new ApiError(0, 'offline')))
    const { rerender } = open()
    rerender({ pos: at(11) })
    await step()
    // not answered: queued as before, to go out by its time
    expect(queued()).toEqual([expect.objectContaining({ locator: 'page:11' })])
    expect(queued()[0]).not.toHaveProperty('ifUpdatedAt')
    // …the queue sent it; the next move finds it there
    saveReading.mockImplementationOnce(async () => Promise.reject(await conflict('page:11', LAST)))
    rerender({ pos: at(12) })
    await step()
    expect(sent()).toEqual([['page:11', ROOT], ['page:12', ROOT], ['page:12', LAST]])
  })

  it('queues an unanswered save with its condition: the page may close before the answer', async () => {
    saveReading.mockImplementation(() => new Promise(() => {}))
    const { rerender } = open()
    rerender({ pos: at(11) })
    window.dispatchEvent(new Event('pagehide'))
    expect(queued()).toEqual([expect.objectContaining({ locator: 'page:11', ifUpdatedAt: ROOT })])
  })

  it('sends one save at a time, the next under the answer to the one before', async () => {
    let answer: (p: ItemProgress) => void = () => {}
    saveReading.mockImplementationOnce(() => new Promise<ItemProgress>((r) => (answer = r)))
    const { rerender } = open()
    rerender({ pos: at(11) })
    await step()
    rerender({ pos: at(12) })
    await step()
    expect(sent()).toEqual([['page:11', ROOT]])
    await act(async () => answer(stored('page:11', LATER)))
    expect(sent()).toEqual([['page:11', ROOT], ['page:12', LATER]])
  })
})

describe('useReadingProgress: coming back to a reader left open', () => {
  const opened = { ...at(10), updatedAt: ROOT }
  const onRemote = vi.fn((_p: ReadingPosition) => true)
  const open = () =>
    renderHook(({ pos }: { pos: ReadingPosition | null }) => useReadingProgress(5, pos, opened, onRemote), {
      initialProps: { pos: null as ReadingPosition | null },
    })
  const back = () => act(async () => void document.dispatchEvent(new Event('visibilitychange')))
  const focus = () => act(async () => void window.dispatchEvent(new Event('focus')))
  const step = () => act(() => vi.advanceTimersByTimeAsync(2000))

  beforeEach(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    localStorage.clear()
    onRemote.mockClear()
    saveReading.mockReset()
    saveReading.mockImplementation((_id, locator) => Promise.resolve(stored(locator as string, LAST)))
    getProgress.mockReset()
    getProgress.mockResolvedValue(stored('page:80', LATER))
  })

  it('goes to the newer place of another device, without saving it back', async () => {
    const { rerender, unmount } = open()
    await back()
    expect(getProgress).toHaveBeenCalledWith(5)
    expect(onRemote).toHaveBeenCalledWith({ locator: 'page:80', fraction: 0.5 })
    window.dispatchEvent(new Event('pagehide'))
    await step()
    expect(saveReading).not.toHaveBeenCalled()
    // read on from there: under that place's time
    rerender({ pos: at(81) })
    await step()
    expect(sent()).toEqual([['page:81', LATER]])
    unmount()
  })

  it('does not save what was read before the jump again', async () => {
    const { rerender, unmount } = open()
    rerender({ pos: at(11) })
    await step()
    getProgress.mockResolvedValue(stored('page:80', '2026-12-31T13:00:00.000Z'))
    await focus()
    expect(onRemote).toHaveBeenCalledTimes(1)
    window.dispatchEvent(new Event('pagehide'))
    unmount()
    expect(saveReading).toHaveBeenCalledTimes(1)
  })

  it('stays where it is when the reader has moved here', async () => {
    const { rerender } = open()
    rerender({ pos: at(11) }) // not sent yet
    await focus()
    expect(onRemote).not.toHaveBeenCalled()
    await step()
    // the condition is still the place seen before: the server refuses
    expect(sent()).toEqual([['page:11', ROOT]])
  })

  it('stays when the reader moved while the answer was on its way', async () => {
    let answer: (p: ItemProgress) => void = () => {}
    getProgress.mockImplementation(() => new Promise<ItemProgress>((r) => (answer = r)))
    const { rerender } = open()
    await focus()
    rerender({ pos: at(11) })
    await step()
    await act(async () => answer(stored('page:80', LATER)))
    expect(onRemote).not.toHaveBeenCalled()
  })

  it('goes there although the reader drew itself again meanwhile', async () => {
    let answer: (p: ItemProgress) => void = () => {}
    getProgress.mockImplementation(() => new Promise<ItemProgress>((r) => (answer = r)))
    const { rerender } = open()
    rerender({ pos: at(11) })
    await step()
    await focus()
    rerender({ pos: at(11) }) // the same page, a new object
    await act(async () => answer(stored('page:80', '2026-12-31T13:00:00.000Z')))
    expect(onRemote).toHaveBeenCalledTimes(1)
  })

  it('stays while its own save is still on the way', async () => {
    saveReading.mockImplementation(() => new Promise(() => {}))
    const { rerender } = open()
    rerender({ pos: at(11) })
    await step()
    await focus()
    expect(onRemote).not.toHaveBeenCalled()
  })

  it('stays when nothing newer is stored, or the book was marked unread', async () => {
    getProgress.mockResolvedValue(stored('page:10', ROOT))
    open()
    await focus()
    getProgress.mockResolvedValue(stored('', LATER))
    await focus()
    expect(onRemote).not.toHaveBeenCalled()
  })

  it('does not ask while looking at another profile’s page', async () => {
    const { result } = open()
    act(() => result.current.hold(true))
    await focus()
    expect(getProgress).not.toHaveBeenCalled()
  })

  it('keeps the old condition when the book is not ready to go there', async () => {
    onRemote.mockReturnValueOnce(false)
    const { rerender } = open()
    await focus()
    rerender({ pos: at(11) })
    await step()
    expect(sent()).toEqual([['page:11', ROOT]])
  })
})
