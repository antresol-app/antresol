// The narrowest phone (320 pt, an iPhone SE), in Russian (the longest words)
// and in English: nothing scrolls sideways, a settings row keeps its chevron
// and cuts a long value with an ellipsis, and a plain row (ui/List) keeps its
// text a column it can be read in, without a word broken inside (a button or a
// group of them goes under the text — after its label and its hint — when the
// two do not fit, a switch or a pop-up stays on the label's line and the text
// gives way), never cuts a
// button's words and never lets its control leave the row. The causes were in
// the primitives (ui/Button, ui/List, the section list's rows), so this walks
// the screens that use them.
import type { Page } from '@playwright/test'
import { expect, setupAdmin, test } from './vault'

test.use({ library: 'empty', fakes: true, viewport: { width: 320, height: 700 } })

const PAGES = ['/', '/movies', '/series', '/manage', '/settings', '/settings/accounts', '/manage/settings/library', '/manage/settings/heavy', '/manage/settings/processing', '/manage/settings/kindle', '/manage/health', '/manage/processing', '/manage/channels', '/manage/processing/compression', '/manage/processing/compression/history', '/manage/settings/watching']

const widths = () => ({ inner: window.innerWidth, scroll: document.documentElement.scrollWidth })

/** What a row of the section list or a plain settings row does wrong, by CSS-module class prefix. */
async function rowProblems(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const bad: string[] = []
    // the section list: a row is a link whose content must fit it, the chevron inside
    for (const a of document.querySelectorAll<HTMLElement>('nav a[class*="_navItem_"]')) {
      if (a.scrollWidth > a.clientWidth) bad.push(`row "${a.textContent}" overflows by ${a.scrollWidth - a.clientWidth}px`)
      const chevron = a.querySelector('svg:last-child')
      if (chevron && chevron.getBoundingClientRect().right > a.getBoundingClientRect().right) bad.push(`row "${a.textContent}": chevron out of the row`)
    }
    // a plain row (ui/List): the text keeps a column it can be read in and never breaks a word
    // inside; a compact control (a switch, a pop-up, an icon button) stays on the label's line, any
    // other (a button, a group of them, a field) goes under the text when it does not fit — after
    // the label and its hint, bar and live line, never between them — and nothing leaves the row
    const rectsOf = (el: Element) => {
      const r = document.createRange()
      r.selectNodeContents(el)
      return [...r.getClientRects()].filter((x) => x.width > 0.5)
    }
    const NOT_COMPACT = 'button:not([data-row-compact]), input, textarea, select, a'
    for (const row of document.querySelectorAll<HTMLElement>('[class*="_row_"]')) {
      if (getComputedStyle(row).display === 'none' || row.closest('[hidden]')) continue
      const box = row.getBoundingClientRect()
      const text = row.querySelector<HTMLElement>('[class*="_text_"]')
      if (box.width === 0 || !text) continue
      const label = text.querySelector<HTMLElement>('[class*="_label_"]') ?? text
      const name = (label.textContent ?? '').trim().slice(0, 36)
      // a word is never broken inside: with the break rules off, the label still fits its column
      const was = [label.style.overflowWrap, label.style.wordBreak, text.style.overflowWrap] as [string, string, string]
      label.style.overflowWrap = 'normal'
      label.style.wordBreak = 'normal'
      text.style.overflowWrap = 'normal'
      const broken = label.scrollWidth > label.clientWidth + 1 && !label.querySelector('[class*="_mono"]')
      ;[label.style.overflowWrap, label.style.wordBreak, text.style.overflowWrap] = was
      if (broken) bad.push(`"${name}": a word of the label is broken inside`)
      const ctl = row.querySelector<HTMLElement>(':scope > [class*="_body_"] > [class*="_line_"] > [class*="_control_"]')
      const compact = ctl ? !ctl.querySelector(NOT_COMPACT) : false
      // its column: 6 rem, unless its own words are shorter (a compact control's row gives way to the longest word)
      const w = text.getBoundingClientRect().width
      const wrapped = label.style.whiteSpace
      label.style.whiteSpace = 'nowrap'
      const natural = label.scrollWidth
      label.style.whiteSpace = wrapped
      if (!compact && w + 0.5 < Math.min(96, natural) && !/_wide_/.test(row.className)) bad.push(`"${name}": its text column is ${Math.round(w)}px`)
      // a button's words are never cut
      for (const b of row.querySelectorAll<HTMLElement>('button:not([data-row-compact])')) {
        if (b.closest('[class*="_linkButton_"]')) continue
        for (const el of [b, ...b.querySelectorAll<HTMLElement>('*')]) {
          const cs = getComputedStyle(el)
          if (el.scrollWidth > el.clientWidth + 1 && (cs.overflowX === 'hidden' || cs.textOverflow === 'ellipsis')) {
            bad.push(`"${name}": the button "${(b.textContent ?? '').trim().slice(0, 20)}" is cut`)
            break
          }
        }
      }
      if (!ctl) continue
      const kids = [...ctl.children].map((c) => c.getBoundingClientRect()).filter((r) => r.width > 0)
      if (!kids.length) continue
      const top = Math.min(...kids.map((r) => r.top))
      const bottom = Math.max(...kids.map((r) => r.bottom))
      const left = Math.min(...kids.map((r) => r.left))
      const right = Math.max(...kids.map((r) => r.right))
      // the control is inside its row: nothing hangs out of its top, bottom or sides (a group of buttons on two lines included)
      if (bottom > box.bottom + 0.5 || top < box.top - 0.5) bad.push(`"${name}": its control leaves the row`)
      if (right > box.right + 0.5 || left < box.left - 0.5) bad.push(`"${name}": its control leaves the row sideways`)
      // a compact control stays on the label's line (its text is `display: contents`: the label is the box)
      if (compact && (top + bottom) / 2 > label.getBoundingClientRect().bottom + 0.5) bad.push(`"${name}": a compact control dropped under the text`)
      // a control that went under the text (it shares the text's columns) starts below all of it:
      // the label, then its hint, bar and live line, then the control, as iOS lays them
      const t = text.getBoundingClientRect()
      if (!compact && Math.min(t.right, right) - Math.max(t.left, left) > 0.5) {
        for (const part of text.children) {
          if (part.getBoundingClientRect().bottom > top + 0.5) bad.push(`"${name}": its control stands before the ${/_hint_/.test(part.className) ? 'hint' : /_progress_/.test(part.className) ? 'bar' : 'label'}`)
        }
      }
      // the text and the control never overlap (a segmented control has a line of its own)
      if (!ctl.querySelector('[role="radiogroup"]')) {
        for (const l of rectsOf(text)) {
          if (Math.min(l.bottom, bottom) - Math.max(l.top, top) > 0.5 && Math.min(l.right, right) - Math.max(l.left, left) > 0.5) {
            bad.push(`"${name}": its text reaches its control`)
            break
          }
        }
      }
    }
    return bad
  })
}

for (const lang of ['ru', 'en']) {
  test(`320 pt, ${lang}: no sideways scroll, rows keep their chevron, a readable text column and every control in the row`, async ({ page }) => {
    await page.addInitScript((l) => localStorage.setItem('vault.uiLanguage', l), lang)
    await setupAdmin(page.request)
    for (const path of PAGES) {
      await page.goto(path)
      await page.waitForLoadState('networkidle')
      expect(await page.evaluate(widths), `${path} scrolls sideways`).toEqual({ inner: 320, scroll: 320 })
      expect(await rowProblems(page), path).toEqual([])
    }
  })
}
