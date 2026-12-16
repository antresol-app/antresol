// «Настройки сервера → Медиатека → Папки на сервере»: the checks of the
// first-run wizard, kept for later. Each library's folders (several per
// kind, added from the folder browser over what is mounted into the server,
// marked «Только для взрослых» or «Скрыть из общих подборок»; a change is
// checked at once and takes effect when applied: the server restarts for a
// few seconds for other folders, marks apply at once; taking out a folder
// asks first, its titles leave the library), and the write test with
// «Проверить» and the fix to copy when the server may not write: each
// library folder's row says whether writing works, the media folder and the
// transcoding folder have their own rows below (never a second list of the
// same folders).
// Its own endpoint (/api/settings/storage), not the settings object: until
// folders are picked here the server's VAULT_*_DIR apply.
import { useState } from 'react'
import { useT } from '../../i18n'
import { GroupedSection, ListRow, ListSelectRow } from '../../ui/List'
import { Notice } from '../../ui/Notice'
import { RemoveConfirm, StorageFolders } from '../../components/storage/StorageFolders'
import { StoragePerms } from '../../components/storage/StoragePerms'
import { useStorage } from '../../components/storage/useStorage'
import { Spinner } from '../../ui/Spinner'
import m from './Manage.module.css'

export function StorageSection() {
  const t = useT()
  const storage = useStorage()
  const [saved, setSaved] = useState(false)
  const [manual, setManual] = useState(false)
  const [asking, setAsking] = useState<null | { reset: boolean }>(null)
  const { view } = storage

  if (!view) {
    return (
      <GroupedSection title={t('storage.title')}>
        <ListRow label={t('storage.title')}>
          {storage.error ? (
            <span className={m.problem} role="alert">
              {storage.error}
            </span>
          ) : (
            <span className={m.spinnerRow} role="status">
              <Spinner track className={m.spinner} />
            </span>
          )}
        </ListRow>
      </GroupedSection>
    )
  }

  const apply = async (reset: boolean, confirm = false) => {
    // titles would leave the library: ask first
    if (!confirm && !reset && storage.removals.length > 0) {
      setAsking({ reset })
      return
    }
    setAsking(null)
    setSaved(false)
    const moves = reset || storage.moves
    const ok = await storage.save(reset, confirm)
    if (ok) {
      setSaved(true)
      setManual(!view.restarts && moves)
    }
  }
  const disabled = storage.busy || storage.restarting
  return (
    <>
      {storage.restarting && <Notice tone="accent">{t('wizard.restarting')}</Notice>}
      {storage.slow && <Notice tone="warning">{t('wizard.restartSlow')}</Notice>}
      {storage.error && (
        <div className={m.problem} role="alert">
          {storage.error}
        </div>
      )}
      <GroupedSection title={t('storage.title')} footer={t('storage.settings.footer')}>
        {/* the actions are rows of their own, as in iOS Settings (accent words) */}
        {storage.dirty && <ListSelectRow tone="accent" label={view.restarts && storage.moves ? t('storage.apply') : t('storage.applyManual')} disabled={disabled} onSelect={() => void apply(false)} />}
        {view.custom && !storage.dirty && <ListSelectRow tone="accent" label={t('storage.reset')} disabled={disabled} onSelect={() => void apply(true)} />}
        {saved && !storage.dirty && !manual && <ListRow label={t('storage.saved')} />}
        {manual && <ListRow label={t('storage.restartManual')} />}
        <ListSelectRow
          tone="accent"
          label={storage.busy && !storage.restarting ? t('storage.checking') : t('storage.check')}
          hint={t('storage.perms')}
          disabled={disabled}
          onSelect={() => void storage.recheck()}
        />
      </GroupedSection>
      <StorageFolders storage={storage} entries={false} />
      {(asking || storage.confirmNeeded) && (
        <RemoveConfirm
          removals={storage.removals}
          busy={storage.busy}
          onCancel={() => {
            setAsking(null)
            storage.dismissConfirm()
          }}
          onConfirm={() => void apply(asking?.reset ?? false, true)}
        />
      )}
      {/* the library's folders say their write test in their rows above: only the others here */}
      <StoragePerms view={view} libraryFolders={false} title={t('storage.perms.serverFolders')} />
    </>
  )
}
