import { useState } from 'react'

import { Input } from '@/components/common/Input'

/** 视频时长：按「起始 – 结束」批量添加，展开成整数秒；起始=结束即单个时长。 */
export function DurationRangeField({
  values,
  onChange,
  disabled,
}: {
  values: number[]
  onChange: (values: number[]) => void
  disabled?: boolean
}) {
  const [start, setStart] = useState('')
  const [end, setEnd] = useState('')
  const [error, setError] = useState('')

  function add(): void {
    const rawStart = start.trim()
    const rawEnd = end.trim()
    if (!rawStart && !rawEnd) return
    const from = Number(rawStart || rawEnd)
    const to = Number(rawEnd || rawStart)
    if (!Number.isInteger(from) || !Number.isInteger(to) || from <= 0 || to <= 0) {
      setError('时长需为大于 0 的整数秒')
      return
    }
    if (from > to) {
      setError('起始时长不能大于结束时长')
      return
    }
    if (to - from > 119) {
      setError('单次最多添加 120 个时长')
      return
    }
    const merged = [...values]
    for (let value = from; value <= to; value++) {
      if (!merged.includes(value)) merged.push(value)
    }
    merged.sort((a, b) => a - b)
    onChange(merged)
    setStart('')
    setEnd('')
    setError('')
  }

  return (
    <div>
      <div className="cap-range-add">
        <Input
          className="cap-range-add__field"
          type="number"
          min={1}
          inputMode="numeric"
          placeholder="起始"
          aria-label="起始时长（秒）"
          value={start}
          disabled={disabled}
          onChange={(e) => setStart(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault()
              add()
            }
          }}
        />
        <span className="muted">–</span>
        <Input
          className="cap-range-add__field"
          type="number"
          min={1}
          inputMode="numeric"
          placeholder="结束"
          aria-label="结束时长（秒）"
          value={end}
          disabled={disabled}
          onChange={(e) => setEnd(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault()
              add()
            }
          }}
        />
        <button
          type="button"
          className="btn btn-sm"
          disabled={disabled || (!start.trim() && !end.trim())}
          onClick={add}
        >
          添加范围
        </button>
      </div>
      {error ? <div className="cap-empty cap-warn">{error}</div> : null}
      <div className="cap-tags">
        {values.map((value) => (
          <span key={value} className="cap-tag">
            {value}s
            <button
              type="button"
              className="cap-tag__x"
              aria-label={`删除 ${value} 秒`}
              disabled={disabled}
              onClick={() => onChange(values.filter((item) => item !== value))}
            >
              ×
            </button>
          </span>
        ))}
      </div>
    </div>
  )
}
