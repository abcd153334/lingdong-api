import {
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent as ReactKeyboardEvent,
  type PointerEvent as ReactPointerEvent,
} from 'react'
import { createPortal } from 'react-dom'

import { Icon } from '@/components/common/Icon'
import { Popover } from '@/components/common/Popover'
import { cn } from '@/lib/utils'

import type { ReasoningPreset } from '../contract/api'

export interface ReasoningPresetPickerProps {
  /** Field 注入的控件 id，必须转交给触发器 button 才能保持 label 与控件的关联。 */
  id?: string
  value: string
  presets: ReasoningPreset[]
  disabled?: boolean
  onChange: (presetId: string) => void
}

interface PresetGroupView {
  group: string
  items: Array<{ preset: ReasoningPreset; index: number }>
}

interface PresetHint {
  preset: ReasoningPreset
  anchor: HTMLElement
}

const HIDDEN_TIP_STYLE: CSSProperties = {
  position: 'fixed',
  left: 0,
  top: 0,
  visibility: 'hidden',
}

/** 按目录顺序聚合分组，不改写 label/group，不排序。 */
function buildGroups(presets: ReasoningPreset[]): PresetGroupView[] {
  const groups: PresetGroupView[] = []
  for (const preset of presets) {
    const existing = groups.find(group => group.group === preset.group)
    if (existing) existing.items.push({ preset, index: 0 })
    else groups.push({ group: preset.group, items: [{ preset, index: 0 }] })
  }
  let index = 0
  for (const group of groups) {
    for (const item of group.items) item.index = index++
  }
  return groups
}

/** 悬停/键盘提示：展示目录下发的说明，无说明时不渲染浮层。 */
function presetExplanation(preset: ReasoningPreset): string {
  return preset.tip || preset.description
}

export function ReasoningPresetPicker({
  id,
  value,
  presets,
  disabled = false,
  onChange,
}: ReasoningPresetPickerProps) {
  const [open, setOpen] = useState(false)
  const [active, setActive] = useState(-1)
  const [hint, setHint] = useState<PresetHint | null>(null)
  const [tipStyle, setTipStyle] = useState<CSSProperties>(HIDDEN_TIP_STYLE)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const tipRef = useRef<HTMLDivElement>(null)
  const uid = useId()
  const listId = `${uid}-list`

  const groupViews = useMemo(() => buildGroups(presets), [presets])
  const rows = useMemo(
    () => groupViews.flatMap(group => group.items.map(item => item.preset)),
    [groupViews],
  )
  const nonePreset = useMemo(() => presets.find(preset => preset.id === 'none'), [presets])
  const normalizedValue = value === '' || value === 'none' ? 'none' : value
  const selectedPreset = useMemo(
    () => presets.find(preset => preset.id === normalizedValue) ?? null,
    [presets, normalizedValue],
  )
  const selectedId = selectedPreset?.id ?? normalizedValue
  const triggerLabel = selectedPreset
    ? selectedPreset.label
    : normalizedValue === 'none'
      ? nonePreset?.label ?? '不声明思考'
      : '未匹配（需重新选择）'

  function optionId(index: number): string {
    return `${uid}-opt-${index}`
  }

  function hideHint(): void {
    setHint(null)
  }

  function close(): void {
    setOpen(false)
    hideHint()
  }

  function showHint(preset: ReasoningPreset | null, anchor: HTMLElement | null): void {
    if (disabled || !anchor || !preset || !presetExplanation(preset)) return
    setHint({ preset, anchor })
  }

  function openPanel(): void {
    if (disabled) return
    const selectedIndex = rows.findIndex(preset => preset.id === selectedId)
    setActive(selectedIndex >= 0 ? selectedIndex : 0)
    setOpen(true)
  }

  function commit(index: number): void {
    if (disabled) return
    const preset = rows[index]
    if (!preset) return
    onChange(preset.id)
    close()
    triggerRef.current?.focus()
  }

  function move(next: number): void {
    if (rows.length === 0) return
    const index = (next + rows.length) % rows.length
    setActive(index)
    const el = listRef.current?.querySelector<HTMLElement>(`[data-idx="${index}"]`)
    el?.scrollIntoView?.({ block: 'nearest' })
    showHint(rows[index], el ?? null)
  }

  function onTriggerKeyDown(e: ReactKeyboardEvent<HTMLButtonElement>): void {
    if (disabled) return
    if (!open) {
      if (e.key === 'Enter' || e.key === ' ' || e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault()
        openPanel()
      }
      return
    }
    switch (e.key) {
      case 'ArrowDown':
        e.preventDefault()
        move(active + 1)
        break
      case 'ArrowUp':
        e.preventDefault()
        move(active - 1)
        break
      case 'Home':
        e.preventDefault()
        move(0)
        break
      case 'End':
        e.preventDefault()
        move(Math.max(rows.length - 1, 0))
        break
      case 'Enter':
      case ' ':
        e.preventDefault()
        commit(active)
        break
      case 'Escape':
        e.preventDefault()
        e.stopPropagation()
        close()
        break
      case 'Tab':
        e.stopPropagation()
        close()
        break
      default:
        break
    }
  }

  function onTriggerPointerEnter(e: ReactPointerEvent<HTMLButtonElement>): void {
    if (e.pointerType && e.pointerType !== 'mouse') return
    showHint(selectedPreset, triggerRef.current)
  }

  function onTriggerPointerLeave(e: ReactPointerEvent<HTMLButtonElement>): void {
    if (e.pointerType && e.pointerType !== 'mouse') return
    hideHint()
  }

  function onOptionPointerEnter(
    e: ReactPointerEvent<HTMLDivElement>,
    preset: ReasoningPreset,
    index: number,
  ): void {
    if (e.pointerType && e.pointerType !== 'mouse') return
    setActive(index)
    showHint(preset, e.currentTarget)
  }

  function onOptionPointerLeave(e: ReactPointerEvent<HTMLDivElement>): void {
    if (e.pointerType && e.pointerType !== 'mouse') return
    const target = e.currentTarget
    setHint(current => (current?.anchor === target ? null : current))
  }

  useEffect(() => {
    if (!disabled) return
    setOpen(false)
    setHint(null)
  }, [disabled])

  useEffect(() => {
    if (!hint) return
    const handleScroll = (event: Event): void => {
      if (event.target instanceof Node && listRef.current?.contains(event.target)) return
      setHint(null)
    }
    const handleResize = (): void => setHint(null)
    window.addEventListener('resize', handleResize)
    window.addEventListener('scroll', handleScroll, true)
    return () => {
      window.removeEventListener('resize', handleResize)
      window.removeEventListener('scroll', handleScroll, true)
    }
  }, [hint])

  useLayoutEffect(() => {
    if (!hint) return
    const pop = tipRef.current
    if (!pop) return
    const rect = hint.anchor.getBoundingClientRect()
    const viewportWidth = window.innerWidth
    const viewportHeight = window.innerHeight
    const width = Math.min(288, Math.max(200, viewportWidth - 16))
    const height = pop.offsetHeight
    let left = rect.right + 8
    if (left + width > viewportWidth - 8) left = rect.left - width - 8
    if (left < 8) left = Math.min(Math.max(8, rect.left), Math.max(8, viewportWidth - width - 8))
    let top = rect.top
    if (height > 0 && top + height > viewportHeight - 8) top = viewportHeight - height - 8
    if (top < 8) top = 8
    setTipStyle({ position: 'fixed', left, top, width, zIndex: 1200, visibility: 'visible' })
  }, [hint])

  const hintText = hint ? presetExplanation(hint.preset) : ''

  return (
    <>
      <div className="cap-rp">
        <button
          id={id}
          ref={triggerRef}
          type="button"
          role="combobox"
          className={cn('esel', 'cap-rp__trigger', open && 'is-open')}
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-controls={open ? listId : undefined}
          aria-activedescendant={open && active >= 0 ? optionId(active) : undefined}
          aria-label={`思考适配：${triggerLabel}`}
          disabled={disabled}
          onClick={event => {
            event.stopPropagation()
            if (open) close()
            else openPanel()
          }}
          onKeyDown={onTriggerKeyDown}
          onPointerEnter={onTriggerPointerEnter}
          onPointerLeave={onTriggerPointerLeave}
          onFocus={() => showHint(selectedPreset, triggerRef.current)}
          onBlur={hideHint}
        >
          <span className="cap-rp__trigger-label">{triggerLabel}</span>
          <Icon name="chevronDown" size={12} className={cn('esel-caret', open && 'is-open')} />
        </button>
      </div>

      <Popover
        open={open}
        onClose={close}
        anchorRef={triggerRef}
        id={listId}
        role="listbox"
        ariaLabel="思考适配"
        className="cap-rp__pop"
        prefer="below"
        gap={4}
        maxHeight={360}
      >
        <div className="cap-rp__head">
          <span>选择思考协议预设</span>
          <span className="cap-rp__sub">悬停查看适用模型</span>
        </div>
        <div
          ref={listRef}
          className="cap-rp__list"
          onWheel={hideHint}
          onTouchMove={hideHint}
        >
          {groupViews.map(group => (
            <div key={group.group}>
              <div className="cap-rp__group">{group.group}</div>
              {group.items.map(({ preset, index }) => {
                const selected = preset.id === selectedId
                return (
                  <div
                    key={preset.id}
                    id={optionId(index)}
                    data-idx={index}
                    role="option"
                    aria-selected={selected}
                    className={cn(
                      'cap-rp__opt',
                      selected && 'is-on',
                      index === active && 'is-active',
                    )}
                    onPointerMove={() => setActive(index)}
                    onPointerEnter={event => onOptionPointerEnter(event, preset, index)}
                    onPointerLeave={onOptionPointerLeave}
                    onClick={() => commit(index)}
                  >
                    <span className="cap-rp__opt-label">{preset.label}</span>
                    <span className="cap-rp__opt-side">
                      {selected ? (
                        <Icon name="check" size={13} className="cap-rp__check" />
                      ) : null}
                      <span className="cap-rp__info" aria-hidden="true">
                        ?
                      </span>
                    </span>
                  </div>
                )
              })}
            </div>
          ))}
        </div>
        <div className="cap-rp__foot">应用后可在下方继续调整档位、默认开关与注入字段</div>
      </Popover>

      {hint && hintText
        ? createPortal(
            <div ref={tipRef} className="cap-rp__tip" role="tooltip" style={tipStyle}>
              <span className="cap-rp__tip-title">{hint.preset.label}</span>
              <span className="cap-rp__tip-text">{hintText}</span>
            </div>,
            document.body,
          )
        : null}
    </>
  )
}
