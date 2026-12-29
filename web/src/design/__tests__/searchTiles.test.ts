// «Поиск»'s section tiles: white bold titles sit on them, so every colour a
// tile's gradient runs through holds 3:1 against white (Apple HIG: bold text),
// the six look different, and each is made of colour tokens only. The apps
// use the same six.
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

const SRC = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
const tokens = readFileSync(path.join(SRC, 'design/tokens.css'), 'utf8')
const search = readFileSync(path.join(SRC, 'pages/Search.tsx'), 'utf8')

const value = (name: string): string => {
  const m = new RegExp(`^\\s*--${name}:\\s*([^;]+);`, 'm').exec(tokens)
  if (!m) throw new Error(`no token --${name}`)
  return m[1]!.trim()
}
/** var(--x) chains down to a hex colour. */
const hex = (name: string): string => {
  const v = value(name)
  const ref = /^var\(--([\w-]+)\)$/.exec(v)
  return ref ? hex(ref[1]!) : v
}
const luminance = (h: string) => {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const c = parseInt(h.slice(i, i + 2), 16) / 255
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!
}
/** The colours of the tile a TILES entry names: the stops of its gradient token. */
const stops = (token: string): string[] => {
  const v = value(token)
  const ref = /^var\(--([\w-]+)\)$/.exec(v)
  if (ref) return stops(ref[1]!)
  const found = [...v.matchAll(/var\(--([\w-]+)\)/g)].map((m) => hex(m[1]!))
  expect(v.startsWith('linear-gradient(') && found.length >= 2, `--${token}: ${v}`).toBe(true)
  return found
}
const tiles = [...search.matchAll(/key: '(\w+)'.*?grad: 'var\(--([\w-]+)\)'/g)].map((m) => ({ key: m[1]!, token: m[2]! }))

describe('search tiles', () => {
  it('has the six sections', () => {
    expect(tiles.map((t) => t.key)).toEqual(['movies', 'series', 'music', 'books', 'audiobooks', 'comics'])
  })
  it('keeps the white title readable on every colour of every tile', () => {
    const low = tiles.flatMap(({ key, token }) =>
      stops(token)
        .map((c) => ({ key, colour: c, ratio: Math.round((1.05 / (luminance(c) + 0.05)) * 100) / 100 }))
        .filter((x) => x.ratio < 3),
    )
    expect(low).toEqual([])
  })
  it('gives no two tiles the same colours', () => {
    const all = tiles.map((t) => stops(t.token).join(' '))
    expect(new Set(all).size).toBe(tiles.length)
  })
})
