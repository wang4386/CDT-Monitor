import { Children, cloneElement, isValidElement, useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import type { KeyboardEvent, ReactElement, ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { Check, ChevronDown, Search } from 'lucide-react'

export type SelectOption = { value: string; label: string; meta?: string }
type SelectPosition = { left: number; top: number; width: number; maxHeight: number; placement: 'up' | 'down' }

/* Small form controls shared by App.tsx settings sections and the
   backup tab. Moved verbatim from App.tsx. */
export function Field({ label, children, className = '', note }: { label: string; children: ReactNode; className?: string; note?: ReactNode }) {
  const id = useId()
  const noteId = note ? `${id}-note` : undefined
  const linked = Children.map(children, (child) => {
    if (!isValidElement(child) || (child.type !== NumberInput && !['input', 'textarea', 'select'].includes(String(child.type)))) return child
    const element = child as ReactElement<{ id?: string; 'aria-describedby'?: string }>
    return cloneElement(element, {
      id: element.props.id || id,
      'aria-describedby': element.props['aria-describedby'] || noteId,
    })
  })
  return (
    <div className={className ? `field ${className}` : 'field'}>
      <label htmlFor={id}>{label}</label>
      <div className="input-shell">{linked}</div>
      {note && <div className="field__note" id={noteId}>{note}</div>}
    </div>
  )
}
/* Keeps the text as typed. Values within the limits are reported at once;
   an empty or out-of-range one is corrected when the field loses focus. */
export function NumberInput({ value, min, max, fallback, onChange, ...rest }: { id?: string; value: number; min: number; max: number; fallback: number; disabled?: boolean; onChange: (value: number) => void }) {
  const [draft, setDraft] = useState<string | null>(null)
  const change = (text: string) => {
    setDraft(text)
    const number = Number(text)
    if (text !== '' && Number.isFinite(number) && number >= min && number <= max) onChange(Math.round(number))
  }
  const finish = () => {
    if (draft === null) return
    const number = Number(draft)
    onChange(draft === '' || !Number.isFinite(number) ? fallback : Math.round(Math.min(max, Math.max(min, number))))
    setDraft(null)
  }
  return <input {...rest} type="number" min={min} max={max} step={1} inputMode="numeric" value={draft ?? value} onChange={(event) => change(event.target.value)} onBlur={finish} />
}
export function Segmented({ value, options, onChange }: { value: string; options: readonly (readonly [string, string])[]; onChange: (value: string) => void }) {
  const rootRef = useRef<HTMLDivElement>(null)
  const [thumb, setThumb] = useState<{ left: number; width: number } | null>(null)
  const selectedIndex = options.findIndex(([key]) => key === value)

  const measureThumb = useCallback(() => {
    const root = rootRef.current
    const selected = root?.querySelectorAll<HTMLButtonElement>('button')[selectedIndex]
    if (!root || !selected) {
      setThumb(null)
      return
    }
    setThumb({ left: selected.offsetLeft, width: selected.offsetWidth })
  }, [selectedIndex, options.length])

  useLayoutEffect(() => {
    measureThumb()
    const root = rootRef.current
    if (!root || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measureThumb)
    observer.observe(root)
    root.querySelectorAll('button').forEach((button) => observer.observe(button))
    return () => observer.disconnect()
  }, [measureThumb])

  return (
    <div className="segmented" ref={rootRef}>
      <span
        className={`segmented__thumb ${thumb ? 'is-ready' : ''}`}
        aria-hidden="true"
        style={thumb ? { left: thumb.left, width: thumb.width } : undefined}
      />
      {options.map(([key, label]) => <button type="button" className={value === key ? 'active' : ''} key={key} onClick={() => onChange(key)}>{label}</button>)}
    </div>
  )
}
export function ToggleRow({ title, icon, checked, onChange }: { title: string; icon: ReactNode; checked: boolean; onChange: (checked: boolean) => void }) { return <label className="toggle-row"><span>{icon}</span><b>{title}</b><input type="checkbox" checked={checked} onChange={(event) => onChange(event.target.checked)} /><i className="toggle"><em /></i></label> }

export function SelectField({ label, value, options, onChange, searchable = false, searchPlaceholder = '搜索选项', disabled = false }: { label: string; value: string; options: SelectOption[]; onChange: (value: string) => void; searchable?: boolean; searchPlaceholder?: string; disabled?: boolean }) {
  const id = useId()
  return <div className="field"><label htmlFor={id}>{label}</label><ElegantSelect id={id} value={value} options={options} onChange={onChange} searchable={searchable} searchPlaceholder={searchPlaceholder} disabled={disabled} /></div>
}

export function ElegantSelect({ id, value, options, onChange, searchable, searchPlaceholder, disabled = false }: { id: string; value: string; options: SelectOption[]; onChange: (value: string) => void; searchable: boolean; searchPlaceholder: string; disabled?: boolean }) {
  const listId = `${id}-listbox`
  const rootRef = useRef<HTMLDivElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const searchRef = useRef<HTMLInputElement>(null)
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [activeIndex, setActiveIndex] = useState(0)
  const [position, setPosition] = useState<SelectPosition | null>(null)
  const selected = options.find((option) => option.value === value)
  const normalizedQuery = query.trim().toLocaleLowerCase('zh-CN')
  const filteredOptions = searchable && normalizedQuery
    ? options.filter((option) => `${option.label} ${option.meta || ''} ${option.value}`.toLocaleLowerCase('zh-CN').includes(normalizedQuery))
    : options
  const activeOptionId = open && filteredOptions[activeIndex] ? `${listId}-option-${activeIndex}` : undefined

  const updatePosition = useCallback(() => {
    const root = rootRef.current
    if (!root) return
    const rect = root.getBoundingClientRect()
    const isMobile = window.matchMedia('(max-width: 640px)').matches
    const viewport = window.visualViewport
    const visibleTop = viewport?.offsetTop ?? 0
    const visibleBottom = Math.min(window.innerHeight, visibleTop + (viewport?.height ?? window.innerHeight))
    const modal = root.closest('.modal-layer')
    const footer = modal?.querySelector<HTMLElement>('.settings-footer, .instance-settings-modal > footer')
    const footerTop = footer?.getBoundingClientRect().top ?? visibleBottom
    const menuBottom = Math.min(visibleBottom - 12, footerTop - (isMobile ? 8 : 0))
    const availableBelow = Math.max(0, menuBottom - rect.bottom - 8)
    const availableAbove = Math.max(0, rect.top - visibleTop - 12)
    const visibleLeft = viewport?.offsetLeft ?? 0
    const visibleRight = Math.min(window.innerWidth, visibleLeft + (viewport?.width ?? window.innerWidth))
    const menuWidth = isMobile ? Math.min(Math.max(rect.width, 160), visibleRight - visibleLeft - 24) : rect.width
    const maxMenuHeight = isMobile ? 420 : 320
    const estimatedHeight = Math.min(maxMenuHeight, filteredOptions.length * 52 + 16)
    const placement = availableBelow >= estimatedHeight || availableBelow >= availableAbove ? 'down' : 'up'
    const available = placement === 'down' ? availableBelow : availableAbove
    const left = Math.min(Math.max(visibleLeft + 12, rect.left), Math.max(visibleLeft + 12, visibleRight - menuWidth - 12))
    setPosition({
      left,
      top: placement === 'down' ? rect.bottom + 8 : rect.top - 8,
      width: menuWidth,
      maxHeight: Math.max(1, Math.min(maxMenuHeight, available - 8)),
      placement,
    })
  }, [filteredOptions.length])

  useLayoutEffect(() => {
    if (!open) return
    updatePosition()
    window.addEventListener('resize', updatePosition)
    window.addEventListener('scroll', updatePosition, true)
    window.visualViewport?.addEventListener('resize', updatePosition)
    window.visualViewport?.addEventListener('scroll', updatePosition)
    return () => {
      window.removeEventListener('resize', updatePosition)
      window.removeEventListener('scroll', updatePosition, true)
      window.visualViewport?.removeEventListener('resize', updatePosition)
      window.visualViewport?.removeEventListener('scroll', updatePosition)
    }
  }, [open, updatePosition])

  useEffect(() => {
    if (!open) return
    const handleOutside = (event: PointerEvent) => {
      const target = event.target as Node
      if (!rootRef.current?.contains(target) && !menuRef.current?.contains(target)) {
        setOpen(false)
        setQuery('')
      }
    }
    document.addEventListener('pointerdown', handleOutside, true)
    return () => document.removeEventListener('pointerdown', handleOutside, true)
  }, [open])

  useEffect(() => {
    if (open && searchable) window.requestAnimationFrame(() => searchRef.current?.focus())
  }, [open, searchable])

  useEffect(() => {
    if (disabled && open) {
      setOpen(false)
      setQuery('')
    }
  }, [disabled, open])

  const openSelect = () => {
    if (disabled) return
    setQuery('')
    setActiveIndex(Math.max(0, options.findIndex((option) => option.value === value)))
    setOpen(true)
  }
  const closeSelect = (restoreFocus = false) => {
    setOpen(false)
    setQuery('')
    if (restoreFocus) window.requestAnimationFrame(() => (rootRef.current?.querySelector('[role="combobox"]') as HTMLElement | null)?.focus())
  }
  const choose = (option: SelectOption) => {
    onChange(option.value)
    closeSelect(true)
  }
  const handleKeyDown = (event: KeyboardEvent) => {
    if (disabled) return
    if (!open && ['ArrowDown', 'ArrowUp', 'Enter', ' '].includes(event.key)) {
      event.preventDefault()
      openSelect()
      return
    }
    if (!open) return
    if (event.key === 'Escape') {
      event.preventDefault()
      closeSelect(true)
    } else if (event.key === 'Tab') {
      closeSelect()
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      if (filteredOptions.length) setActiveIndex((index) => (index + (event.key === 'ArrowDown' ? 1 : -1) + filteredOptions.length) % filteredOptions.length)
    } else if (event.key === 'Enter' && filteredOptions[activeIndex]) {
      event.preventDefault()
      choose(filteredOptions[activeIndex])
    }
  }

  const menu = position && (
    <div ref={menuRef} id={listId} role="listbox" className={`select-popover select-popover--${position.placement}`} style={{ left: position.left, top: position.top, width: position.width, maxHeight: position.maxHeight }}>
      {filteredOptions.length ? filteredOptions.map((option, index) => (
        <button type="button" role="option" id={`${listId}-option-${index}`} aria-selected={option.value === value} className={`select-option ${index === activeIndex ? 'active' : ''}`} key={option.value} onMouseMove={() => setActiveIndex(index)} onClick={() => choose(option)}>
          <span className="select-option__label">{option.label}</span>
          <span className="select-option__aside">{option.meta && <code>{option.meta}</code>}{option.value === value && <Check aria-hidden="true" />}</span>
        </button>
      )) : <div className="select-empty"><Search aria-hidden="true" /><span>未找到匹配选项</span></div>}
    </div>
  )

  return <div className={`select-control ${open ? 'open' : ''}`} ref={rootRef}>
    {searchable && open && !disabled ? <div className="select-search"><Search aria-hidden="true" /><input ref={searchRef} id={id} role="combobox" aria-autocomplete="list" aria-expanded="true" aria-controls={listId} aria-activedescendant={activeOptionId} autoComplete="off" spellCheck={false} value={query} placeholder={searchPlaceholder} onChange={(event) => { setQuery(event.target.value); setActiveIndex(0) }} onKeyDown={handleKeyDown} /><ChevronDown className="select-chevron" aria-hidden="true" /></div> : <button id={id} type="button" role="combobox" aria-haspopup="listbox" aria-expanded={open} aria-controls={listId} aria-activedescendant={activeOptionId} disabled={disabled} aria-disabled={disabled || undefined} className="select-trigger" onClick={() => !disabled && (open ? closeSelect() : openSelect())} onKeyDown={handleKeyDown}><span className="select-trigger__label">{selected?.label || value || '请选择'}</span>{selected?.meta && <code>{selected.meta}</code>}<ChevronDown className="select-chevron" aria-hidden="true" /></button>}
    {open && !disabled && menu && createPortal(menu, document.body)}
  </div>
}
