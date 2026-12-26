// A sheet of facts («История сжатия», a job's sheet) at phone and window widths: every label starts at the group's one left
// edge and is whole words, a long value wraps beside it, nothing is cut or leaves its row. It is the one place where rows, a
// message and long figures stand together in a sheet, so it holds ui/Sheet and ui/List to it for every other sheet.
import { expect, setupAdmin, test } from './vault'

test.use({ library: 'empty', fakes: true })

const GB = 1024 ** 3
const job = {
  id: 1, fileId: 5, title: 'Episode 9', show: 'A Show With Quite a Long Name', season: 1, episode: 9, source: 'manual', state: 'skipped', reason: 'quality',
  sizeBefore: 2.9 * GB, sizeAfter: 0, estAfter: GB, createdAt: '2026-11-27T10:00:00Z', finishedAt: '2026-11-27T12:00:00Z', origUntil: null, canRevert: false,
  startedAt: null, progress: 0, eta: 0, error: 'under the balanced floor (mean SSIM 0.980; every window SSIM 0.980, p5 0.968): mean SSIM 0.9843, worst SSIM 0.9761 at 540 s',
  quality: { tier: 'balanced', mode: 'icq', value: 24, ssim: 0.9843, worstSsim: 0.9761, worstAtMs: 32_540_000, worstP5: 0.97, worstLift: 0.96, xpsnr: 41.5, vmaf: 95.2, windows: 5 },
}

for (const width of [320, 393, 1440]) {
  for (const locale of ['ru', 'en'] as const) {
    test(`a job's sheet at ${width} pt, ${locale}`, async ({ page }, info) => {
      await page.setViewportSize({ width, height: 852 })
      await setupAdmin(page.request)
      await page.addInitScript((l) => localStorage.setItem('vault.uiLanguage', l), locale)
      await page.route('**/api/admin/optimize/jobs?*', (r) =>
        r.fulfill({ json: { jobs: [job], totals: { freed: 0, pendingOriginals: 0, pendingSaving: 0, nextPurge: null, queued: 0 }, counts: { skipped: 1 } } }),
      )
      await page.goto('/manage/processing/compression/history')
      await page.getByRole('button', { name: /Episode 9/ }).click()
      const sheet = page.getByRole('dialog')
      await expect(sheet).toBeVisible()
      // the slide up has ended
      await sheet.evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)))
      const bad = await sheet.evaluate((el) => {
        const out: string[] = []
        const starts = new Set<number>()
        for (const row of el.querySelectorAll('li')) {
          const label = row.querySelector('[class*="_label_"]')!
          const name = label.textContent ?? ''
          const range = document.createRange()
          range.selectNodeContents(label)
          const text = [...range.getClientRects()]
          starts.add(Math.round(text[0]!.left))
          if (text.length > name.trim().split(/\s+/).length) out.push(`"${name}" is split inside a word`)
          const box = row.getBoundingClientRect()
          const value = row.querySelector('[class*="_value_"]')
          if (value) {
            const v = value.getBoundingClientRect()
            if (v.right > box.right || value.scrollWidth > value.clientWidth) out.push(`the value of "${name}" is cut or out of its row`)
            if (text.some((t) => t.right > v.left && t.bottom > v.top && t.top < v.bottom)) out.push(`"${name}" reaches its value`)
          }
        }
        if (starts.size !== 1) out.push(`the labels start at ${[...starts].join(', ')}`)
        return out
      })
      expect(bad).toEqual([])
      await page.screenshot({ path: info.outputPath(`job-${width}-${locale}.png`) })
      await sheet.getByRole('button', { name: /Подробнее|Details/ }).click()
      await expect(page.getByText(/every window SSIM/)).toBeVisible()
    })
  }
}
