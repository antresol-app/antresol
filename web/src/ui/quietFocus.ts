import { takesText } from './keyboard'

// The focus ring is for the keyboard. A browser draws it on the focused
// element at any key press, so a control clicked with the mouse got one when
// the next key was a shortcut (Space, an arrow in the player). What took the
// focus from a pointer is marked and shows no ring (tokens.css) until Tab or
// the focus leaves it; a field for text always shows where the caret is.

const QUIET = 'data-quiet-focus'

export function setQuietFocus(el: Element, on: boolean) {
  if (on) el.setAttribute(QUIET, '')
  else el.removeAttribute(QUIET)
}

/** Watches the page's focus; the answer stops it. */
export function bindQuietFocus(doc: Document = document): () => void {
  let pointer = false
  const quiet = (el: EventTarget | null) => {
    if (el instanceof HTMLElement && el !== doc.body) setQuietFocus(el, pointer && !takesText(el))
  }
  const onPointer = (e: PointerEvent) => {
    pointer = true
    // the focus may be there already, from the keyboard
    if (e.target instanceof Node && doc.activeElement?.contains(e.target)) quiet(doc.activeElement)
  }
  const onKey = (e: KeyboardEvent) => {
    pointer = false
    if (e.key === 'Tab' && doc.activeElement) setQuietFocus(doc.activeElement, false)
  }
  const onFocus = (e: FocusEvent) => quiet(e.target)
  const onBlur = (e: FocusEvent) => e.target instanceof Element && setQuietFocus(e.target, false)
  doc.addEventListener('pointerdown', onPointer, true)
  doc.addEventListener('keydown', onKey, true)
  doc.addEventListener('focusin', onFocus, true)
  doc.addEventListener('focusout', onBlur, true)
  return () => {
    doc.removeEventListener('pointerdown', onPointer, true)
    doc.removeEventListener('keydown', onKey, true)
    doc.removeEventListener('focusin', onFocus, true)
    doc.removeEventListener('focusout', onBlur, true)
  }
}
