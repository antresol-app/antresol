// ListRow tells the control it holds that it stands on the row's own line, at
// the trailing edge (a plain row): a pop-up (ui/Select) is then its choice
// alone, as iOS 26's Settings draws one, where a control under the text or in
// a toolbar keeps its capsule.
import { createContext, useContext, type ReactNode } from 'react'

const Ctx = createContext(false)

export const RowLine = ({ children }: { children: ReactNode }) => <Ctx value>{children}</Ctx>

/** The caller is a control on a plain row's line. */
export const useRowLine = () => useContext(Ctx)
