import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'
import { Select, type SelectItem } from '@/components/common/Select'

import { CapSection } from './CapSection'
import type { ExtraParam } from './rules'

const TYPES: SelectItem[] = [
  ['string', '文本'],
  ['number', '数字'],
  ['integer', '整数'],
  ['boolean', '布尔'],
]
const TARGETS: SelectItem[] = [
  ['body', 'body'],
  ['query', 'query'],
  ['form', 'form'],
]

function blankParam(): ExtraParam {
  return {
    key: '',
    label: '',
    type: 'string',
    control: 'text',
    target: { in: 'body', name: '' },
  }
}

export function ExtraParamsPanel({
  params,
  onChange,
  disabled,
}: {
  params: ExtraParam[]
  onChange: (params: ExtraParam[]) => void
  disabled?: boolean
}) {
  function patch(index: number, next: Partial<ExtraParam>): void {
    onChange(params.map((param, i) => (i === index ? { ...param, ...next } : param)))
  }

  return (
    <CapSection
      icon="rows"
      title="额外请求参数"
      action={
        <button
          type="button"
          className="btn btn-sm"
          disabled={disabled}
          onClick={() => onChange([...params, blankParam()])}
        >
          添加参数
        </button>
      }
    >
      {params.map((param, index) => (
        <div key={index} className="cap-param">
          <div className="cap-param__head">
            <span>{param.label || param.key || `参数 ${index + 1}`}</span>
            <button
              type="button"
              className="btn btn-sm"
              disabled={disabled}
              onClick={() => onChange(params.filter((_, i) => i !== index))}
            >
              删除
            </button>
          </div>
          <div className="form-grid">
            <Field label="参数名" req>
              <Input
                value={param.key}
                disabled={disabled}
                onChange={e => patch(index, { key: e.target.value })}
              />
            </Field>
            <Field label="中文名称" req>
              <Input
                value={param.label}
                disabled={disabled}
                onChange={e => patch(index, { label: e.target.value })}
              />
            </Field>
            <Field label="类型">
              <Select
                value={param.type}
                items={TYPES}
                disabled={disabled}
                onChange={e => patch(index, { type: e.target.value as ExtraParam['type'] })}
              />
            </Field>
            <Field label="落位">
              <Select
                value={param.target.in}
                items={TARGETS}
                disabled={disabled}
                onChange={e =>
                  patch(index, { target: { ...param.target, in: e.target.value as ExtraParam['target']['in'] } })
                }
              />
            </Field>
            <Field label="字段名" req>
              <Input
                value={param.target.name}
                disabled={disabled}
                onChange={e => patch(index, { target: { ...param.target, name: e.target.value } })}
              />
            </Field>
            <Field label="默认值">
              <Input
                value={String(param.default ?? '')}
                disabled={disabled}
                onChange={e => patch(index, { default: e.target.value })}
              />
            </Field>
          </div>
        </div>
      ))}
      {params.length === 0 ? <div className="cap-empty">还没有额外参数</div> : null}
    </CapSection>
  )
}
