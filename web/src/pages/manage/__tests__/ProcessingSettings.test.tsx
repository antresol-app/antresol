// «Настройки сервера → Обработка»: links with what is set there, and the short
// pages they open (/manage/settings/processing/:part).
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router'
import type { OptimizeSettings } from '../../../api/optimize'
import type { TranscodingView } from '../../../api/types'
import { ProcessingLinks, ProcessingPart } from '../ProcessingSettings'
import { defaults, json, stubFetch, view } from './optimizeFixtures'

const transcoding = (status: Partial<TranscodingView['status']> = {}): TranscodingView => ({
  settings: { mode: 'auto', device: '', tonemap: true, hevc: true },
  defaults: { mode: 'auto', device: '', tonemap: true, hevc: true },
  custom: false,
  devices: ['/dev/dri/renderD128'],
  status: { mode: 'qsv', name: 'Intel Quick Sync', requested: 'auto', device: '/dev/dri/renderD128', hevc: true, tonemapGpu: true, tonemapCpu: true, probes: [{ mode: 'qsv', ok: true }], probedAt: '2026-11-14T15:00:00Z', ...status },
})

function stub(tc: TranscodingView | null, settings: OptimizeSettings | null) {
  stubFetch((c) => {
    if (c.path === '/api/settings/transcoding') return tc ? json(tc) : json({ error: 'нет' }, 500)
    if (c.path === '/api/settings/optimize') return settings ? json(view({ settings })) : json({ error: 'нет' }, 500)
    if (c.path === '/api/admin/voclean') return json({ done: 0, queued: 0, failed: 0, notEligible: 0, backfill: false })
    return undefined
  })
}

function Where() {
  return <span data-testid="where">{useLocation().pathname}</span>
}

const links = () =>
  render(
    <MemoryRouter initialEntries={['/manage/settings/processing']}>
      <Routes>
        <Route path="/manage/settings/processing" element={<ProcessingLinks />} />
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  )
const part = (name: string) =>
  render(
    <MemoryRouter initialEntries={[`/manage/settings/processing/${name}`]}>
      <Routes>
        <Route path="/manage/settings/processing/:part" element={<ProcessingPart />} />
        <Route path="*" element={<Where />} />
      </Routes>
    </MemoryRouter>,
  )
const link = (name: string) => screen.getByRole('link', { name: new RegExp(`^${name}`) })

afterEach(() => vi.unstubAllGlobals())

describe('the links', () => {
  it('say what is set and lead to their pages', async () => {
    stub(transcoding(), defaults())
    links()
    expect(await screen.findByText('Видеокарта')).toBeInTheDocument()
    expect(await screen.findByText('Вручную')).toBeInTheDocument()
    expect(link('Перекодирование')).toHaveAttribute('href', '/manage/settings/processing/transcoding')
    expect(link('Сжатие медиатеки')).toHaveAttribute('href', '/manage/settings/processing/compression')
    expect(link('Очищенные озвучки')).toHaveAttribute('href', '/manage/settings/processing/cleaning')
  })

  it.each([{ auto: true }, { autoLibrary: true }])('compression by itself (%o) is «Автоматически»', async (patch) => {
    stub(transcoding(), { ...defaults(), ...patch })
    links()
    expect(await screen.findByText('Автоматически')).toBeInTheDocument()
  })

  it('the CPU, chosen or for want of a working GPU', async () => {
    stub(transcoding({ mode: 'none', name: 'software', requested: 'none', probes: [] }), defaults())
    const chosen = links()
    expect(await screen.findByText('Процессор')).toBeInTheDocument()
    chosen.unmount()
    stub(transcoding({ probes: [{ mode: 'qsv', ok: false, error: 'x' }] }), defaults())
    links()
    expect(await screen.findByText('Процессор')).toBeInTheDocument()
  })

  it('leave out a value that could not be read', async () => {
    stub(null, null)
    links()
    await screen.findByRole('link', { name: 'Перекодирование' })
    expect(link('Сжатие медиатеки')).toHaveTextContent(/^Сжатие медиатеки$/)
    expect(screen.queryByRole('alert')).toBeNull()
  })
})

describe('the pages', () => {
  it.each([
    ['transcoding', 'Перекодирование', 'Обработка', '/manage/settings/processing'],
    ['compression', 'Сжатие медиатеки', 'Обработка', '/manage/settings/processing'],
    ['advanced', 'Дополнительно', 'Сжатие медиатеки', '/manage/settings/processing/compression'],
    ['cleaning', 'Очищенные озвучки', 'Обработка', '/manage/settings/processing'],
  ])('%s has its title and the way back', async (name, title, back, to) => {
    stub(transcoding(), defaults())
    part(name)
    expect(screen.getByRole('heading', { level: 2, name: title })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: back })).toHaveAttribute('href', to)
    expect(document.title).toMatch(new RegExp(`^${title}`))
  })

  it('«Дополнительно» has the rare settings, reached from the compression’s page', async () => {
    stub(transcoding(), defaults())
    part('compression')
    await userEvent.click(await screen.findByRole('link', { name: 'Дополнительно' }))
    expect(screen.getByRole('button', { name: 'Минимальная выгода: 15 %' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Оставлять свободным: 10 % диска' })).toBeInTheDocument()
  })

  it('an unknown part goes to «Обработка»', () => {
    stub(null, null)
    part('nope')
    expect(screen.getByTestId('where')).toHaveTextContent(/^\/manage\/settings\/processing$/)
  })
})
