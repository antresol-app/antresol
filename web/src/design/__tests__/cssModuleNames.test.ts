// A `styles.name` that its module does not define reads as `undefined` and
// puts the class "undefined" in the DOM, and the style the name stood for is
// missing without a sound (LyricsView's synced words lost theirs in a rename).
import path from 'node:path'
import { describe, expect, it } from 'vitest'
import { read, ROOT, sourceFiles } from './ratchet'

/** The class names a stylesheet writes, in selectors (its comments left out). */
function definedClasses(css: string): Set<string> {
  return new Set([...css.replace(/\/\*[\s\S]*?\*\//g, '').matchAll(/\.(-?[_a-zA-Z][\w-]*)/g)].map((m) => m[1]!))
}

/** The names `styles.x` / `styles['x']` of `source` that the module `css` does not define. */
export function undefinedNames(source: string, css: string): string[] {
  const defined = definedClasses(css)
  const used = [...source.matchAll(/\bstyles\.(\w+)|\bstyles\[['"]([\w-]+)['"]\]/g)].map((m) => m[1] ?? m[2]!)
  return [...new Set(used)].filter((n) => !defined.has(n))
}

describe('what is found', () => {
  it('a name the module lacks, not one it defines or composes', () => {
    const css = '.a { color: red } /* .gone */ .b:hover > .c-d { x: y }'
    expect(undefinedNames('styles.a styles.c-d styles["b"] styles.gone styles.lost styles[\'x-y\']', css)).toEqual(['c', 'gone', 'lost', 'x-y'])
  })
})

describe('CSS module class names', () => {
  it('every styles.name of a component is a class of its stylesheet', () => {
    const problems: string[] = []
    for (const file of sourceFiles((n) => /\.tsx?$/.test(n))) {
      const src = read(file)
      const m = /import\s+styles\s+from\s+'(\.[^']+\.module\.css)'/.exec(src)
      if (!m) continue
      let css: string
      try {
        css = read(path.relative(ROOT, path.resolve(ROOT, path.dirname(file), m[1]!)).split(path.sep).join('/'))
      } catch {
        problems.push(`${file}: ${m[1]} is not there`)
        continue
      }
      for (const n of undefinedNames(src, css)) problems.push(`${file}: styles.${n} is not in ${m[1]}`)
    }
    expect(problems).toEqual([])
  })
})
