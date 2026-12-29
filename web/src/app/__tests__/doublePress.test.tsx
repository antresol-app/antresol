import { describe, expect, it } from 'vitest'
import { createRouter } from '../routes'

describe('the app’s router', () => {
  it('a second «Смотреть» for where the browser already is adds no entry of its own', async () => {
    const router = createRouter()
    const before = window.history.length
    await router.navigate('/watch/5', { state: { ownChosen: true } })
    await router.navigate('/watch/5', { state: { ownChosen: true } })
    expect(window.history.length).toBe(before + 1)
    // another address, or the same one carrying something else, is a step of its own
    await router.navigate('/watch/6')
    await router.navigate('/watch/6', { state: { ownChosen: true } })
    expect(window.history.length).toBe(before + 3)
    router.dispose()
  })

  it('a second press on a «Смотреть» that is a link adds no entry either', async () => {
    const router = createRouter()
    const before = window.history.length
    // what a <Link> hands the router: the keys are there, the values are not (the page it compares
    // with is still the one before the first press)
    const press = () => router.navigate('/watch/7', { replace: false, state: undefined })
    await press()
    await press()
    expect(window.history.length).toBe(before + 1)
    router.dispose()
  })
})
