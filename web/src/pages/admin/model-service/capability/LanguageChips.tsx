import { useMemo, useRef, useState } from 'react'

import { Input } from '@/components/common/Input'

import type { CapOption } from './rules'

export interface LanguageOption {
  value: string
  label: string
}

export function languageLabel(code: string, languages: readonly LanguageOption[]): string {
  return languages.find(item => item.value === code)?.label || code
}

function displayLabel(option: CapOption, languages: readonly LanguageOption[]): string {
  const catalogLabel = languageLabel(option.value, languages)
  if (catalogLabel !== option.value) return catalogLabel
  return option.label || option.value
}

function resolveLanguage(raw: string, languages: readonly LanguageOption[]): LanguageOption | null {
  const input = raw.trim()
  if (!input) return null
  const lower = input.toLowerCase()
  const byCode = languages.find(item => item.value.toLowerCase() === lower)
  if (byCode) return byCode
  const byLabel = languages.find(item => item.label === input || item.label.toLowerCase() === lower)
  if (byLabel) return byLabel
  const partial = languages.filter(
    item => item.label.includes(input) || item.value.toLowerCase().includes(lower),
  )
  return partial.length === 1 ? partial[0] : null
}

/** 语种专用多选：中文 chip 展示 + 中文/代码搜索添加；保留选项元数据与标签。 */
export function LanguageChips({
  options,
  languages,
  disabled = false,
  onChange,
}: {
  options: CapOption[]
  languages: readonly LanguageOption[]
  disabled?: boolean
  onChange: (next: CapOption[]) => void
}) {
  const [draft, setDraft] = useState('')
  const [open, setOpen] = useState(false)
  const blurTimer = useRef<ReturnType<typeof setTimeout> | null>(null)

  const selectedCodes = useMemo(() => new Set(options.map(option => option.value)), [options])
  const suggestions = useMemo(() => {
    const keyword = draft.trim().toLowerCase()
    return languages
      .filter(
        item =>
          !selectedCodes.has(item.value) &&
          (!keyword ||
            item.label.toLowerCase().includes(keyword) ||
            item.value.toLowerCase().includes(keyword)),
      )
      .slice(0, 20)
  }, [draft, languages, selectedCodes])

  function addLanguage(option: LanguageOption): void {
    if (selectedCodes.has(option.value)) return
    onChange([...options, { value: option.value, label: option.label }])
    setDraft('')
    setOpen(false)
  }

  function addDraft(): void {
    const raw = draft.trim()
    if (!raw) return
    const resolved = resolveLanguage(raw, languages)
    if (resolved) {
      addLanguage(resolved)
      return
    }
    if (/^[A-Za-z0-9_-]+$/.test(raw)) {
      addLanguage({ value: raw, label: languageLabel(raw, languages) })
    }
  }

  function removeLanguage(value: string): void {
    onChange(options.filter(option => option.value !== value))
  }

  return (
    <div className="cap-tags cap-lang-chips">
      {options.map(option => {
        const label = displayLabel(option, languages)
        return (
          <span key={option.value} className="cap-tag" title={`${label} · ${option.value}`}>
            {label}
            <button
              type="button"
              className="cap-tag__x"
              aria-label={`删除 ${label}`}
              disabled={disabled}
              onClick={() => removeLanguage(option.value)}
            >
              ×
            </button>
          </span>
        )
      })}
      <div className="cap-tag-input cap-lang-input">
        <Input
          className="cap-tag-input__field cap-lang-input__field"
          value={draft}
          disabled={disabled}
          placeholder="搜索或输入语种，如 中文 / zh"
          role="combobox"
          aria-expanded={open}
          aria-autocomplete="list"
          onFocus={() => {
            if (blurTimer.current) clearTimeout(blurTimer.current)
            setOpen(true)
          }}
          onBlur={() => {
            blurTimer.current = setTimeout(() => setOpen(false), 120)
          }}
          onChange={event => {
            setDraft(event.target.value)
            setOpen(true)
          }}
          onKeyDown={event => {
            if (event.key === 'Enter') {
              event.preventDefault()
              addDraft()
            } else if (event.key === 'Escape') {
              setOpen(false)
            }
          }}
        />
        <button
          type="button"
          className="cap-tag-input__btn"
          aria-label="添加语种"
          title="添加语种"
          disabled={disabled || !draft.trim()}
          onClick={addDraft}
        >
          +
        </button>
      </div>
      {open && suggestions.length > 0 ? (
        <div className="cap-lang-menu" role="listbox" aria-label="语种候选">
          {suggestions.map(item => (
            <button
              key={item.value}
              type="button"
              role="option"
              className="cap-lang-option"
              onMouseDown={event => {
                event.preventDefault()
                addLanguage(item)
              }}
            >
              <span>{item.label}</span>
              <code>{item.value}</code>
            </button>
          ))}
        </div>
      ) : null}
    </div>
  )
}
