import { useState } from 'react'

import { Input } from '@/components/common/Input'

/** 可增删的字符串胶囊（档位/画幅/格式/语种等；音色走 VoiceListPanel）。 */
export function OptionChips({
  values,
  onChange,
  placeholder,
  numeric = false,
  disabled = false,
}: {
  values: string[]
  onChange: (values: string[]) => void
  placeholder: string
  numeric?: boolean
  disabled?: boolean
}) {
  const [draft, setDraft] = useState('')

  function add(): void {
    const next = draft.trim()
    if (!next) return
    const valuesToAdd = numeric ? next.split(/[,，\s]+/).filter(Boolean) : [next]
    const merged = [...values]
    for (const value of valuesToAdd) {
      if (!merged.includes(value)) merged.push(value)
    }
    onChange(merged)
    setDraft('')
  }

  return (
    <div className="cap-tags">
      {values.map((value) => (
        <span key={value} className="cap-tag">
          {value}
          <button
            type="button"
            className="cap-tag__x"
            aria-label={`删除 ${value}`}
            disabled={disabled}
            onClick={() => onChange(values.filter((item) => item !== value))}
          >
            ×
          </button>
        </span>
      ))}
      <div className="cap-tag-input">
        <Input
          className="cap-tag-input__field"
          value={draft}
          disabled={disabled}
          placeholder={placeholder}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault()
              add()
            }
          }}
        />
        <button
          type="button"
          className="cap-tag-input__btn"
          aria-label="添加"
          title="添加"
          disabled={disabled || !draft.trim()}
          onClick={add}
        >
          +
        </button>
      </div>
    </div>
  )
}
