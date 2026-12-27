import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { bindQuietFocus } from '../quietFocus'

const quiet = (el: Element) => el.hasAttribute('data-quiet-focus')

describe('the focus ring is the keyboard’s', () => {
  let stop = () => {}
  let a: HTMLElement, b: HTMLElement, field: HTMLElement
  beforeEach(() => {
    stop = bindQuietFocus()
    render(
      <>
        <button>a</button>
        <button>b</button>
        <input aria-label="field" />
      </>,
    )
    ;[a, b, field] = [screen.getByText('a'), screen.getByText('b'), screen.getByLabelText('field')]
  })
  afterEach(() => {
    stop()
    cleanup()
  })

  it('a clicked control stays quiet when a shortcut is pressed next', () => {
    fireEvent.pointerDown(a)
    a.focus()
    expect(quiet(a)).toBe(true)
    fireEvent.keyDown(a, { key: ' ' })
    expect(quiet(a)).toBe(true)
  })

  it('Tab shows it, and what Tab goes to', () => {
    fireEvent.pointerDown(a)
    a.focus()
    fireEvent.keyDown(a, { key: 'Tab' })
    expect(quiet(a)).toBe(false)
    b.focus()
    expect(quiet(a) || quiet(b)).toBe(false)
  })

  it('a click on what the keyboard focused takes the ring away', () => {
    fireEvent.keyDown(document.body, { key: 'Tab' })
    a.focus()
    expect(quiet(a)).toBe(false)
    fireEvent.pointerDown(a)
    expect(quiet(a)).toBe(true)
    b.focus()
    expect(quiet(a)).toBe(false)
  })

  it('a text field shows where the caret is', () => {
    fireEvent.pointerDown(field)
    field.focus()
    expect(quiet(field)).toBe(false)
  })
})
