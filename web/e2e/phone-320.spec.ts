// The narrowest phone (320 pt, an iPhone SE), in Russian (the longest words)
// and in English: nothing scrolls sideways, a settings row keeps its chevron
// and cuts a long value with an ellipsis, and a plain row keeps its control on
// the label's line (iOS 26 Settings' rule: the text gives way, wrapping at its
// words; the control never drops under it, never leaves the row, never
// covers the text). The causes were in the primitives (ui/Button, ui/List, the
// section list's rows), so this walks the screens that use them.
import type { Page } from '@playwright/test'
import { expect, setupAdmin, test } from './vault'

test.use({ library: 'empty', fakes: true, viewport: { width: 320, height: 700 } })

const PAGES = ['/', '/movies', '/series', '/manage', '/settings', '/settings/accounts', '/manage/settings/library', '/manage/settings/heavy', '/manage/settings/processing', '/manage/settings/kindle', '/manage/health', '/manage/tasks', '/manage/channels']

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
    // a plain row: the label and the control share a line (ui/List's `line`); the text gives way,
    // so its lines never reach the control, and neither leaves the row
    const lines = (el: Element) => {
      const r = document.createRange()
      r.selectNodeContents(el)
      return [...r.getClientRects()].filter((x) => x.width > 0.5)
    }
    for (const line of document.querySelectorAll<HTMLElement>('[class*="_row_"] > [class*="_body_"] > [class*="_line_"]')) {
      const row = line.closest('li')!.getBoundingClientRect()
      const text = line.querySelector<HTMLElement>(':scope > [class*="_text_"]')
      // the control's own box is 0 high (it never sets the row's height): its content is what is drawn
      const content = line.querySelector<HTMLElement>(':scope > [class*="_control_"]')?.firstElementChild?.getBoundingClientRect()
      if (!text || !content || getComputedStyle(line).display === 'none' || content.width === 0) continue
      const name = text.textContent?.trim().slice(0, 40)
      const isSegmented = Boolean(line.querySelector('[role="radiogroup"]'))
      for (const l of lines(text)) {
        if (l.right > row.right + 0.5) bad.push(`"${name}": its text is out of the row`)
        // a segmented control has a line of its own under the text; every other control is on the text's line
        const overlapsY = Math.min(l.bottom, content.bottom) - Math.max(l.top, content.top) > 0.5
        if (!isSegmented && overlapsY && Math.min(l.right, content.right) - Math.max(l.left, content.left) > 0.5) bad.push(`"${name}": its text reaches its control`)
      }
      if (content.right > row.right + 0.5 || content.left < row.left - 0.5) bad.push(`"${name}": its control leaves the row`)
      // on the label's line: the control's centre is within the row's first text line, unless a segmented control has its own
      const first = text.getBoundingClientRect()
      if (!isSegmented && (content.top + content.bottom) / 2 > first.bottom + 0.5) bad.push(`"${name}": its control dropped under the text`)
    }
    return bad
  })
}

for (const lang of ['ru', 'en']) {
  test(`320 pt, ${lang}: no sideways scroll, rows keep their chevron and their control on the label's line`, async ({ page }) => {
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
