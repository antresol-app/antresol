// Every permission a manifest may ask for is said in words at install, in
// both languages: the list is the server's (internal/addons/manifest.go).
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import en from '../../../i18n/en/addons'
import ru from '../../../i18n/ru/addons'

const manifest = readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../../../internal/addons/manifest.go'), 'utf8')
const known = manifest.match(/knownPerms = map\[string\]bool\{([^}]*)\}/)?.[1] ?? ''
const perms = [...known.matchAll(/"([^"]+)": true/g)].map((m) => m[1]!)

describe('addon permissions', () => {
  it('has words for each one the server knows', () => {
    expect(perms.length).toBeGreaterThan(5)
    for (const catalog of [ru, en] as Record<string, unknown>[]) expect(perms.filter((p) => !catalog[`addons.permission.${p}`])).toEqual([])
  })
})
