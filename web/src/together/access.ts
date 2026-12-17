// What the pages outside the player need of Watch Together: whether it is there, and starting a session. Nothing
// here loads the voice room's library (that is the player's: useTogether).
import { useEffect, useState } from 'react'
import { createTogether, getTogetherConfig, joinTogether } from '../api/client'
import type { TogetherConfig, TogetherJoin } from '../api/types'

// Whether Watch Together is there at all: asked once per page load (it changes only when somebody sets the voice
// service up), by whoever draws a button. An older server has no route: no button.
let config: Promise<TogetherConfig> | undefined
export function loadTogetherConfig(): Promise<TogetherConfig> {
  config ??= getTogetherConfig().catch(() => ({ available: false }))
  return config
}
/** Forgets the answer (a test's own, or after an admin has set the service up). */
export function resetTogetherConfig() {
  config = undefined
}

export function useTogetherConfig(): TogetherConfig | null {
  const [cfg, setCfg] = useState<TogetherConfig | null>(null)
  useEffect(() => {
    let live = true
    void loadTogetherConfig().then((c) => live && setCfg(c))
    return () => {
      live = false
    }
  }, [])
  return cfg
}

/** Opens a session on the title with the profiles asked, and joins it: the join to hand the player. */
export async function startTogether(itemId: number, invite: number[]): Promise<TogetherJoin> {
  const s = await createTogether(itemId, invite)
  return joinTogether(s.id)
}
