// A text preview that the server refuses says why in the interface language:
// its request carries Accept-Language like every other one (a browser's own
// header may be Russian while the interface is English).
import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import type { FileEntry } from '../../../api/types'
import { setLanguagePref } from '../../../i18n'
import { QuickLook } from '../QuickLook'

const entry: FileEntry = { name: 'notes.txt', path: 'notes.txt', isDir: false, size: 12, mtime: '2026-12-01T10:00:00Z', kind: 'text' }

describe('QuickLook text preview', () => {
  it('asks in the interface language and shows the server’s answer', async () => {
    setLanguagePref('en')
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(JSON.stringify({ error: 'File not found' }), { status: 404, headers: { 'Content-Type': 'application/json' } }))
    render(<QuickLook root="media" entries={[entry]} path="notes.txt" onNavigate={() => {}} onClose={() => {}} onOpenItem={() => {}} />)
    expect(await screen.findByText('File not found')).toBeInTheDocument()
    await waitFor(() => expect(fetchSpy).toHaveBeenCalled())
    expect(fetchSpy.mock.calls[0]![1]).toMatchObject({ headers: { 'Accept-Language': 'en' } })
  })
})
