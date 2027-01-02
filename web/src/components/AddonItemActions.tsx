// The item page's actions that addons add: round buttons after the core
// ones (phone tiles too), or, with `inMenu`, rows of «Ещё». Each one is drawn
// inside its own boundary, so an addon whose visible() or button throws drops
// out and the page says so under the row; a run() that fails says so too, and
// the text a run() returns shows there in a notice. An element a run()
// returns is drawn (the addon's sheet) until it calls close(). `watchWay`
// entries are neither: they are ways of the page's «Смотреть ▾». The `inRow`
// panels (a toggle with a state of its own) end the row.
import { useEffect, useState, type ReactNode } from 'react'
import type { ItemDetail } from '../api/types'
import { errorText } from '../api/client'
import { useT } from '../i18n'
import { IconButton } from '../ui/IconButton'
import { MenuItem } from '../ui/Menu'
import type { Contribution } from '../addons/registry'
import { AddonBoundary, useAddonLabel, useAddonSheet, useAddonSlot } from '../addons/slots'
import { Icon } from './Icon'
import { ItemPanels } from './ItemPanels'

type Report = { onProblem: (text: string) => void; onNotice: (text: string) => void }
type Action = Contribution<'itemActions'>

function RoundAction({ action, item, busy, onRun }: { action: Action; item: ItemDetail; busy: boolean; onRun: () => void }) {
  const label = useAddonLabel(action.addonId)
  if (action.visible && !action.visible(item)) return null
  return <IconButton size="lg" icon={action.icon} label={label(action.label)} tile disabled={busy} onClick={onRun} />
}

function MenuAction({ action, busy, onRun }: { action: Action; busy: boolean; onRun: () => void }) {
  const label = useAddonLabel(action.addonId)
  return <MenuItem icon={<Icon name={action.icon} size={18} />} label={label(action.label)} disabled={busy} onSelect={onRun} />
}

/** The menu's entries the item shows; `broken`: a visible() threw (asked here: «Ещё» must know before it opens). */
function menuEntries(actions: Action[], item: ItemDetail) {
  let broken = false
  const shown = actions.filter((a) => {
    if (!a.inMenu || a.watchWay) return false
    try {
      return !a.visible || a.visible(item)
    } catch (e) {
      console.warn(`antresol: addon ${a.addonId} action failed`, e)
      broken = true
      return false
    }
  })
  return { shown, broken }
}

/**
 * The addons' actions for `item`: `buttons` for the row, `menu` the rows of
 * «Ещё» (`hasMenu`: there are some). `onProblem` (a failure) and `onNotice`
 * (what an action said) get the text to show under the row ('' clears it).
 */
export function useAddonItemActions(item: ItemDetail, { onProblem, onNotice, onBroken }: { onBroken: () => void } & Report) {
  const t = useT()
  const actions = useAddonSlot('itemActions')
  const sheet = useAddonSheet(() => onProblem(t('addons.actionFailed')))
  const { closeAll } = sheet
  // a sheet is of the item it was opened on
  useEffect(() => closeAll(), [item.id, closeAll])
  // the actions that run now, by their place in the list
  const [running, setRunning] = useState<readonly number[]>([])
  const run = async (action: Action, i: number) => {
    setRunning((r) => [...r, i])
    onProblem('')
    onNotice('')
    try {
      const said = await sheet.run(action.addonId, (close) => action.run(item, close))
      if (typeof said === 'string') onNotice(said)
    } catch (e) {
      console.warn(`antresol: addon ${action.addonId} action failed`, e)
      onProblem(errorText(e, t('addons.actionFailed')))
    } finally {
      setRunning((r) => r.filter((x) => x !== i))
    }
  }
  const menu = menuEntries(actions, item)
  useEffect(() => {
    if (menu.broken) onBroken()
  }, [menu.broken, onBroken])

  const slot = (action: Action, i: number, child: ReactNode) => (
    <AddonBoundary key={`${action.addonId}:${i}`} addonId={action.addonId} fallback={null} onError={onBroken}>
      {child}
    </AddonBoundary>
  )
  return {
    buttons: (
      <>
        {actions.map((a, i) =>
          a.watchWay || a.inMenu ? null : slot(a, i, <RoundAction action={a} item={item} busy={running.includes(i)} onRun={() => void run(a, i)} />),
        )}
        {/* the addons' toggles of the row («Следить»): panels that are buttons, after the actions */}
        <ItemPanels item={item} inRow />
        {sheet.node}
      </>
    ),
    hasMenu: menu.shown.length > 0,
    menu: (close: () => void) =>
      menu.shown.map((a) => {
        const i = actions.indexOf(a)
        return slot(
          a,
          i,
          <MenuAction
            action={a}
            busy={running.includes(i)}
            onRun={() => {
              close()
              void run(a, i)
            }}
          />,
        )
      }),
  }
}
