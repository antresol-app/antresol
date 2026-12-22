// «Menu text» (web/DESIGN.md): a hint or a footer of a settings menu is one
// short sentence, at most 90 characters in English.
import { describe, expect, it } from 'vitest'
import manageLibrary from '../en/manageLibrary'
import manageSettings from '../en/manageSettings'
import optimize from '../en/optimize'
import type { Entry } from '../types'

const MAX = 90

/**
 * TEMPORARY: strings outside the processing menus that are still too long and
 * are being shortened. Take a key off once it fits; add none.
 */
const TOO_LONG_FOR_NOW: string[] = []

describe('the text of the settings menus', () => {
  it(`keeps every «.hint» and «.footer» to ${MAX} characters`, () => {
    const all: Record<string, Entry> = { ...manageSettings, ...manageLibrary, ...optimize }
    const long = Object.entries(all)
      .filter(([key]) => /\.(hint|footer)$/.test(key) && !TOO_LONG_FOR_NOW.includes(key))
      .flatMap(([key, entry]) => (typeof entry === 'string' ? [entry] : Object.values(entry as Record<string, string>)).filter((s) => s.length > MAX).map((s) => `${key} (${s.length})`))
    expect(long, `longer than ${MAX} characters`).toEqual([])
  })
})
