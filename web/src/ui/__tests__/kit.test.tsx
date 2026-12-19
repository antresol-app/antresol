// The kit parts of the foundation batch: Spinner, EmptyState, Skeleton, Slider,
// ListSelectRow, Checkbox's extensions, TextArea, Chips (and the two names it
// keeps for older callers), and what the addon SDK hands out as `ui`.
import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Button } from '../Button'
import { Checkbox } from '../Checkbox'
import { Chips } from '../Chips'
import { EmptyState } from '../EmptyState'
import { FilterChips } from '../FilterChips'
import { IconButton } from '../IconButton'
import { GroupedSection, ListLinkRow, ListRow, ListSelectRow } from '../List'
import { Select } from '../Select'
import { Toggle } from '../Toggle'
import { Sheet } from '../Sheet'
import { Skeleton } from '../Skeleton'
import { Slider } from '../Slider'
import { Spinner } from '../Spinner'
import { TextArea, TextField } from '../TextField'
import { ToggleChips } from '../ToggleChips'
import * as sdkUi from '../../addons/sdkUi'
import { css, rule } from './cssRule'

describe('Spinner', () => {
  it('is decoration without a label and a named image with one', () => {
    const { container, rerender } = render(<Spinner />)
    const ring = container.firstElementChild as HTMLElement
    expect(ring).toHaveAttribute('aria-hidden', 'true')
    expect(ring).toHaveClass('spin')
    rerender(<Spinner label="Загрузка" size="lg" track />)
    expect(screen.getByRole('img', { name: 'Загрузка' })).toHaveClass('spin', 'lg', 'track')
  })

  it('is what a busy Button, IconButton and Sheet draw (one ring, one keyframes)', () => {
    const { container } = render(
      <>
        <Button loading>Сохранить</Button>
        <IconButton icon="plus" label="Добавить" loading />
      </>,
    )
    expect(container.querySelectorAll('.spin')).toHaveLength(2)
    expect(screen.getByRole('button', { name: 'Сохранить' })).toHaveAttribute('aria-busy', 'true')
    render(<Sheet title="Удалить?" busy actions={[{ label: 'Отменить', kind: 'cancel', run: () => {} }, { label: 'Удалить', kind: 'destructive', run: () => {} }]} onCancel={() => {}} />)
    expect(screen.getByRole('img', { name: 'Подождите' })).toHaveClass('spin')
  })
})

describe('EmptyState', () => {
  it('has the title as a heading, the hint, the actions, and reads out a failure', () => {
    render(<EmptyState role="alert" icon={<svg data-testid="glyph" />} title="Пусто" hint="Добавьте файлы" actions={<Button>Повторить</Button>} />)
    expect(screen.getByRole('alert')).toContainElement(screen.getByRole('heading', { level: 2, name: 'Пусто' }))
    expect(screen.getByText('Добавьте файлы')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Повторить' })).toBeInTheDocument()
    expect(screen.getByTestId('glyph')).toBeInTheDocument()
  })

  it('takes the heading level of its page', () => {
    render(<EmptyState as="h1" title="Не найдено" />)
    expect(screen.getByRole('heading', { level: 1 })).toBeInTheDocument()
  })
})

describe('Skeleton', () => {
  it('is hidden from assistive tech and keeps the caller’s class and style', () => {
    const { container } = render(<Skeleton tone="soft" className="mine" style={{ width: 20 }} />)
    const el = container.firstElementChild as HTMLElement
    expect(el).toHaveAttribute('aria-hidden', 'true')
    expect(el).toHaveClass('mine', 'soft')
    expect(el.style.width).toBe('20px')
  })
})

describe('Slider', () => {
  it('is a named range input that reports numbers and carries its fraction for the track', () => {
    const onChange = vi.fn()
    render(<Slider label="Громкость" value={0.25} onChange={onChange} valueText="25%" />)
    const input = screen.getByRole('slider', { name: 'Громкость' })
    expect(input).toHaveAttribute('aria-valuetext', '25%')
    expect(input.style.getPropertyValue('--v')).toBe('0.25')
    fireEvent.change(input, { target: { value: '0.5' } })
    expect(onChange).toHaveBeenCalledWith(0.5)
  })

  it('works over any range, and keeps the fraction inside 0…1', () => {
    render(<Slider label="Скорость" min={50} max={150} step={10} value={200} onChange={() => {}} />)
    expect(screen.getByRole('slider').style.getPropertyValue('--v')).toBe('1')
  })

  it('marks put a dot on the track and a word under it, each at its fraction; the dots up to the thumb are marked on', () => {
    render(<Slider label="Баланс" size="large" value={0.5} onChange={() => {}} marks={[0, 0.25, 0.5, 0.75, 1].map((value) => ({ value, label: `${value * 100} %` }))} />)
    const input = screen.getByRole('slider', { name: 'Баланс' })
    const box = input.parentElement!
    const dots = [...box.querySelectorAll('i')]
    expect(dots.map((d) => (d as HTMLElement).style.getPropertyValue('--f'))).toEqual(['0', '0.25', '0.5', '0.75', '1'])
    expect(dots.map((d) => d.hasAttribute('data-on'))).toEqual([true, true, true, false, false])
    const words = [...box.querySelectorAll('span[aria-hidden] > span')]
    expect(words.map((w) => [w.textContent, (w as HTMLElement).style.getPropertyValue('--f')])).toEqual([['0 %', '0'], ['25 %', '0.25'], ['50 %', '0.5'], ['75 %', '0.75'], ['100 %', '1']])
    // the words and dots are not read: the slider's own value text is
    expect(box.querySelectorAll('[aria-hidden]').length).toBe(2)
    expect(input).not.toHaveAttribute('aria-hidden')
  })
})

describe('ListRow, as iOS 26 Settings draws it', () => {
  const rows = (children: React.ReactNode) => render(<GroupedSection>{children}</GroupedSection>)

  it('the text holds the label, then its hint, bar and live line, and the control follows the text: wrapped under it, it comes last', () => {
    rows(
      <ListRow label="Метка" hint="Подсказка" status="Готово" progress={{ value: 0.5, label: 'Ход' }}>
        <Toggle label="Метка" checked onChange={() => {}} />
      </ListRow>,
    )
    const line = screen.getByRole('switch').parentElement!.parentElement!
    expect(line).toHaveClass('line')
    const text = screen.getByText('Метка').parentElement!
    expect(text).toHaveClass('text')
    expect(line.firstElementChild).toBe(text)
    expect(line.lastElementChild!.contains(screen.getByRole('switch'))).toBe(true)
    // in this order, so a control that wraps under the text stands after all of it
    expect([...text.children].map((c) => c.textContent || c.getAttribute('aria-label') || c.getAttribute('role'))).toEqual(['Метка', 'Подсказка', expect.any(String), 'Готово'])
    for (const part of [screen.getByText('Подсказка'), screen.getByRole('status'), screen.getByRole('progressbar')]) expect(text.contains(part)).toBe(true)
    expect(text.compareDocumentPosition(line.lastElementChild!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    // the hint keeps its id for the control that describes itself by it
  })

  it('wide, stack and a figure with a chevron keep their control under the text: the text holds its hint', () => {
    rows(
      <>
        <ListRow wide label="Форма" hint="a">
          <input aria-label="поле" />
        </ListRow>
        <ListRow stack label="Файл" hint="b">
          <span>14 ГБ</span>
        </ListRow>
        <ListRow label="Задача" hint="c" value="35 %" disclosure={null}>
          <button>Запустить</button>
        </ListRow>
      </>,
    )
    for (const hint of ['a', 'b', 'c']) {
      const li = screen.getByText(hint).closest('li')!
      expect(li.querySelector('.line')).toBeNull()
      expect(li.querySelector('.text')!.contains(screen.getByText(hint))).toBe(true)
    }
  })

  it('a row with no control is just its text', () => {
    rows(<ListRow label="Готово" hint="Из 12" />)
    expect(screen.getByText('Готово').closest('li')!.querySelector('.line')).toBeNull()
  })

  it('a compact control (switch, pop-up, icon button) never sets the row’s height or leaves the line; a button takes its place and the text keeps a column', () => {
    rows(
      <>
        <ListRow label="a">
          <Toggle label="a" checked onChange={() => {}} />
        </ListRow>
        <ListRow label="b">
          <Select label="b" value="x" options={[{ value: 'x', label: 'X' }]} onChange={() => {}} />
        </ListRow>
        <ListRow label="c">
          <IconButton icon="ellipsis" label="c" />
        </ListRow>
        <ListRow label="d">
          <Button size="small">Действие</Button>
        </ListRow>
      </>,
    )
    // the parts that never wrap under the text say so; a button does not
    expect(screen.getByRole('switch')).toHaveAttribute('data-row-compact')
    expect(screen.getByRole('button', { name: 'b: X' })).toHaveAttribute('data-row-compact')
    expect(screen.getByRole('button', { name: 'c' })).toHaveAttribute('data-row-compact')
    expect(screen.getByRole('button', { name: 'Действие' })).not.toHaveAttribute('data-row-compact')
    const file = 'ui/List.module.css'
    const compact = '.line:not(:has(> .control :is(button:not([data-row-compact]), input, textarea, select, a)))'
    // (the selector has commas of its own: read the rules by their text)
    const at = (selector: string) => {
      const src = css(file).replace(/\/\*[\s\S]*?\*\//g, '')
      const i = src.indexOf(`${selector} {`)
      expect(i, selector).toBeGreaterThanOrEqual(0)
      return src.slice(i, src.indexOf('}', i))
    }
    // a compact control: the line is a grid, the text's parts its items; the label and the control share the first row, the rest stands under both
    expect(at(compact)).toContain('display: grid')
    expect(at(`${compact} > .text`)).toContain('display: contents')
    expect(at(`${compact} > .text > .label`)).toContain('grid-area: 1 / 1')
    expect(at(`${compact} > .text > :not(.label)`)).toContain('grid-column: 1 / -1')
    expect(at(`${compact} > .control`)).toMatch(/grid-area: 1 \/ 2[\s\S]*height: 0[\s\S]*flex-wrap: nowrap/)
    // anything else: the line wraps, and the text keeps its column (--row-text-min) beside the control
    expect(rule(file, '.line')).toContain('flex-wrap: wrap')
    expect(rule(file, '.line > .text')).toMatch(/flex: 1 1 var\(--row-text-min\)/)
    expect(css('design/tokens.css')).toMatch(/--row-text-min: 9rem/)
    // a segmented control takes a line of its own on a phone; the pop-ups' glyph rows no longer carry the old shrink variant
    expect(css(file)).toContain(".line > .control:has(> [role='radiogroup'])")
    expect(css(file)).not.toMatch(/\.shrink/)
  })

  it('a pop-up on the row’s line is the choice alone (a class), one in a toolbar keeps its capsule', () => {
    rows(
      <ListRow label="Качество">
        <Select label="Качество" value="a" options={[{ value: 'a', label: 'Высокое' }]} onChange={() => {}} />
      </ListRow>,
    )
    expect(screen.getByRole('button', { name: 'Качество: Высокое' })).toHaveClass('inRow')
    const outside = render(<Select label="Звук" value="a" options={[{ value: 'a', label: 'Оригинал' }]} onChange={() => {}} />)
    expect(within(outside.container).getByRole('button', { name: 'Звук: Оригинал' })).not.toHaveClass('inRow')
  })

  it('the pop-up in a row: a phone draws «Value ⌃⌄» in the secondary label colour, regular weight, no capsule; a wide window the 30 pt capsule', () => {
    const file = 'ui/Select.module.css'
    const phone = css(file).slice(css(file).indexOf('@media (max-width: 699px)'))
    expect(phone).toMatch(/\.inRow \{[^}]*background: transparent[^}]*font: var\(--t-list-row\)[^}]*color: var\(--label-2\)/)
    expect(phone).toMatch(/\.inRow \.value \{[^}]*font-weight: normal[^}]*color: var\(--label-2\)/)
    expect(css(file)).toMatch(/@media \(min-width: 700px\) \{\s*\.inRow \{\s*height: var\(--control-h-xs\)/)
    // a finger's 44 pt, centred on the choice whatever its own height
    expect(phone + css(file)).toContain('inset: calc(50% - var(--control-h-md) / 2) calc(-1 * var(--s-2))')
  })

  it('a switch keeps its 31 pt in the layout; the finger’s 44 is a hit area around it', () => {
    const file = 'ui/Toggle.module.css'
    const coarse = css(file).slice(css(file).indexOf('@media (pointer: coarse)'))
    expect(coarse).toMatch(/\.toggle \{[^}]*min-height: var\(--track-h\)/)
    expect(coarse).toMatch(/\.toggle::after \{[^}]*content: ''[^}]*var\(--control-h-md\)/)
  })
})

describe('ListSelectRow', () => {
  it('marks the chosen row pressed with a check and only calls for an enabled one', async () => {
    const pick = vi.fn()
    const { container } = render(
      <GroupedSection>
        <ListSelectRow label="1080p" hint="RU" selected onSelect={() => pick('a')} />
        <ListSelectRow label="720p" selected={false} onSelect={() => pick('b')} />
        <ListSelectRow label="Нет сигнала" selected={false} disabled onSelect={() => pick('c')} />
        <ListSelectRow label="Другой…" onSelect={() => pick('d')} />
      </GroupedSection>,
    )
    expect(screen.getByRole('button', { name: /1080p/ })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: /720p/ })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.getByRole('button', { name: 'Другой…' })).not.toHaveAttribute('aria-pressed')
    // a check is drawn for the chosen row only
    expect(container.querySelectorAll('svg')).toHaveLength(1)
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: /720p/ }))
    await user.click(screen.getByRole('button', { name: /Нет сигнала/ }))
    await user.click(screen.getByRole('button', { name: 'Другой…' }))
    expect(pick.mock.calls).toEqual([['b'], ['d']])
  })
})

describe('Checkbox', () => {
  it('shows a group as indeterminate (the property, which no attribute can set) and follows it', () => {
    const { rerender } = render(<Checkbox label="Все" checked={false} indeterminate onChange={() => {}} />)
    const box = screen.getByRole('checkbox', { name: 'Все' }) as HTMLInputElement
    expect(box.indeterminate).toBe(true)
    rerender(<Checkbox label="Все" checked indeterminate={false} onChange={() => {}} />)
    expect(box.indeterminate).toBe(false)
  })

  it('stays indeterminate while the caller refuses the press (the browser clears it on its own)', async () => {
    const onChange = vi.fn()
    render(<Checkbox label="Все" checked={false} indeterminate onChange={onChange} />)
    const box = screen.getByRole('checkbox', { name: 'Все' }) as HTMLInputElement
    await userEvent.setup().click(box)
    expect(onChange).toHaveBeenCalledWith(true)
    expect(box.indeterminate).toBe(true)
    expect(box.checked).toBe(false)
  })

  it('has no visible label in a table row: aria-label names it', async () => {
    const onChange = vi.fn()
    render(<Checkbox aria-label="Выбрать строку" checked={false} onChange={onChange} />)
    await userEvent.setup().click(screen.getByRole('checkbox', { name: 'Выбрать строку' }))
    expect(onChange).toHaveBeenCalledWith(true)
  })

  it('describes itself with the line under the label', () => {
    render(<Checkbox label="Сохранить" description="Останется в профиле" checked={false} onChange={() => {}} />)
    expect(screen.getByRole('checkbox', { name: 'Сохранить' })).toHaveAccessibleDescription('Останется в профиле')
  })

  it('as a card, the whole card is the box’s label and its target; an off card is not dimmed whole', async () => {
    const onChange = vi.fn()
    const { rerender } = render(
      <Checkbox card className="surface" label={<span><span>Старый сервис</span><span>Найдена база</span></span>} checked={false} onChange={onChange} />,
    )
    const box = screen.getByRole('checkbox', { name: /Старый сервис.*Найдена база/ })
    await userEvent.setup().click(screen.getByText('Найдена база'))
    expect(onChange).toHaveBeenCalledWith(true)
    rerender(<Checkbox card className="surface" label="Старый сервис" checked={false} disabled onChange={onChange} />)
    expect(box.closest('label')).toHaveAttribute('data-disabled')
    // the kit's .45 is for a plain row; a card dims its own parts (a rule after the plain one, at the same weight)
    expect(rule('ui/Checkbox.module.css', '.card[data-disabled]')).toMatch(/opacity:\s*1\b/)
    expect(css('ui/Checkbox.module.css').indexOf('.card[data-disabled]')).toBeGreaterThan(css('ui/Checkbox.module.css').indexOf('.checkbox[data-disabled]'))
  })
})

describe('TextArea', () => {
  it('is a labelled multi-line field with its hint, and reads out an error instead', () => {
    const { rerender } = render(<TextArea label="Заметка" hint="Видна только вам" />)
    const area = screen.getByRole('textbox', { name: 'Заметка' })
    expect(area.tagName).toBe('TEXTAREA')
    expect(area).toHaveAttribute('rows', '4')
    expect(area).toHaveAccessibleDescription('Видна только вам')
    rerender(<TextArea label="Заметка" hint="Видна только вам" error="Слишком длинно" />)
    expect(screen.getByRole('alert')).toHaveTextContent('Слишком длинно')
    expect(area).toHaveAttribute('aria-invalid', 'true')
  })

  it('TextField keeps its hint and error wiring through the shared line', () => {
    render(<TextField label="Время" type="time" error="Нужно время" defaultValue="22:00" />)
    const field = screen.getByLabelText('Время')
    expect(field).toHaveAttribute('type', 'time')
    expect(field).toHaveAccessibleDescription('Нужно время')
  })
})

describe('Chips', () => {
  const chips = [
    { value: 'a', label: 'Все', count: 3 },
    { value: 'b', label: 'Спорт' },
    { value: 'c', label: 'Кино' },
  ]

  it('one choice: radio buttons, one tab stop, the arrow keys move the choice', async () => {
    const onChange = vi.fn()
    render(<Chips label="Группы" chips={chips} value="a" onChange={onChange} />)
    expect(screen.getAllByRole('radio').map((r) => r.getAttribute('tabindex'))).toEqual(['0', '-1', '-1'])
    expect(screen.getByRole('radio', { name: /Все/ })).toHaveAttribute('aria-checked', 'true')
    screen.getByRole('radio', { name: /Все/ }).focus()
    await userEvent.setup().keyboard('{End}')
    expect(onChange).toHaveBeenCalledWith('c')
  })

  it('keeps one tab stop when no chip is chosen (the first)', () => {
    render(<Chips label="Группы" chips={chips} value={'' as 'a'} onChange={() => {}} />)
    expect(screen.getAllByRole('radio').map((r) => r.getAttribute('tabindex'))).toEqual(['0', '-1', '-1'])
  })

  it('several: toggles that report the one pressed, with the children after them', async () => {
    const onChange = vi.fn()
    render(
      <Chips multiple label="Жанры" chips={chips} value={['b']} onChange={onChange}>
        <button type="button">Ещё…</button>
      </Chips>,
    )
    const group = screen.getByRole('group', { name: 'Жанры' })
    expect(group.lastElementChild).toHaveTextContent('Ещё…')
    expect(screen.getByRole('button', { name: 'Спорт' })).toHaveAttribute('aria-pressed', 'true')
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: 'Спорт' }))
    await user.click(screen.getByRole('button', { name: 'Кино' }))
    expect(onChange.mock.calls).toEqual([['b', false], ['c', true]])
  })

  it('only the one-choice chips scroll sideways on a phone; toggles always wrap', () => {
    const sheet = css('ui/Chips.module.css')
    expect(sheet).toMatch(/\.scroller \.chips \{[^}]*flex-wrap: nowrap/)
    expect(sheet).not.toMatch(/\n  \.chips \{[^}]*nowrap/)
  })

  it('FilterChips and ToggleChips are the same component under their old names', async () => {
    const pick = vi.fn()
    const toggle = vi.fn()
    render(
      <>
        <FilterChips label="Группы" chips={chips} value="a" onChange={pick} />
        <ToggleChips label="Жанры" chips={chips} value={[]} onToggle={toggle} />
      </>,
    )
    expect(screen.getByRole('radiogroup', { name: 'Группы' })).toBeInTheDocument()
    await userEvent.setup().click(within(screen.getByRole('group', { name: 'Жанры' })).getByRole('button', { name: 'Кино' }))
    expect(toggle).toHaveBeenCalledWith('c', true)
  })
})

describe('the addon SDK’s ui', () => {
  it('hands out the kit parts', () => {
    for (const name of ['Spinner', 'EmptyState', 'Skeleton', 'Slider', 'ListSelectRow', 'Checkbox', 'TextArea', 'Chips', 'FilterChips', 'ToggleChips', 'RankedList']) {
      expect(sdkUi, name).toHaveProperty(name)
    }
  })
})

describe('ListLinkRow valueTone', () => {
  it('marks the value as a status: the tone is data on it, the dot and the colours are the stylesheet’s', () => {
    render(
      <GroupedSection>
        <ListLinkRow label="a" value="420 мс" valueTone="success" onOpen={() => {}} />
        <ListLinkRow label="b" value="Ошибка 401" valueTone="destructive" onOpen={() => {}} />
        <ListLinkRow label="c" value="12" onOpen={() => {}} />
      </GroupedSection>,
    )
    expect(screen.getByText('420 мс')).toHaveAttribute('data-tone', 'success')
    expect(screen.getByText('Ошибка 401')).toHaveAttribute('data-tone', 'destructive')
    expect(screen.getByText('12')).not.toHaveAttribute('data-tone')
    const file = 'ui/List.module.css'
    expect(rule(file, ".value[data-tone='destructive']")).toContain('--destructive-text')
    expect(rule(file, ".value[data-tone='warning']")).toContain('color: var(--warning)')
    expect(rule(file, ".value[data-tone='success']")).not.toMatch(/(^|[^-])color:/)
  })
})
