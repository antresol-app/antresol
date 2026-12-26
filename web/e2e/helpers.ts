import { readFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { type Page } from '@playwright/test'
import { homeFixture } from './fixtures/home'

const IMAGES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'images')

/**
 * Replaces /api/home and /api/images/* with the curated fixture library (real
 * artwork from fixtures/images). Used only by the screenshot spec, so the
 * reference pictures always show a full, stable Главная.
 */
export async function mockLibrary(page: Page, home = homeFixture) {
  // the app asks /api/home with query parameters (addons, family, scope)
  await page.route(/\/api\/home(\?|$)/, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(home) }),
  )
  await page.route('**/api/images/*', async (route) => {
    const name = decodeURIComponent(new URL(route.request().url()).pathname.split('/').pop() ?? '')
    try {
      const body = await readFile(path.join(IMAGES, path.basename(name)))
      await route.fulfill({ status: 200, contentType: name.endsWith('.png') ? 'image/png' : 'image/jpeg', body })
    } catch {
      await route.fulfill({ status: 404, body: '' })
    }
  })
}

import { ADMIN } from './vault'
export { ADMIN }
