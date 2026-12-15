// A screen's way back in the top bar (a phone: «‹ Настройки» where the brand
// stands, the avatar on the right, as iOS 26's navigation bar has it). The
// shell holds it for the bar: the screen hands it over with useNavBackSlot, the
// bar (TopNav) and the page frame read it with useNavBack. Without a shell
// (a test of one page) nothing takes it and the screen draws its own link.
import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'

export interface NavBack {
  to: string
  label: string
}

interface Slot {
  back: NavBack | null
  set: (back: NavBack | null) => void
}

const Ctx = createContext<Slot | null>(null)

export function NavBackProvider({ children }: { children: ReactNode }) {
  const [back, set] = useState<NavBack | null>(null)
  const slot = useMemo(() => ({ back, set }), [back])
  return <Ctx value={slot}>{children}</Ctx>
}

/** The way back the bar shows now (null: the brand). */
export const useNavBack = (): NavBack | null => useContext(Ctx)?.back ?? null

/**
 * Hands `back` to the bar for as long as the caller is on screen (null: the
 * screen has none now, a wide window). True when the bar takes it, so the
 * screen draws none of its own.
 */
export function useNavBackSlot(back: NavBack | null): boolean {
  const slot = useContext(Ctx)
  const set = slot?.set
  const to = back?.to
  const label = back?.label
  useEffect(() => {
    if (!set || to === undefined || label === undefined) return
    set({ to, label })
    return () => set(null)
  }, [set, to, label])
  return slot !== null && back !== null
}
