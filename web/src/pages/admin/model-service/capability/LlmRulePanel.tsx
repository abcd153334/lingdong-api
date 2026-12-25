import { useState } from 'react'

import { Checkbox } from '@/components/common/Checkbox'
import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'
import { Select } from '@/components/common/Select'
import { SwitchRow } from '@/components/common/SwitchRow'
import { Textarea } from '@/components/common/Textarea'

import type { ModelFieldsResponse } from '../contract/api'
import { CapSection } from './CapSection'
import type { CapabilityRules, LlmRules, ReasoningRules } from './rules'

export function LlmRulePanel({
  rules,
  presets,
  reasoningLevels,
  onChange,
  disabled,
}: {
  rules: CapabilityRules
  presets: NonNullable<ModelFieldsResponse['reasoningPresets']>
  reasoningLevels: Array<[string, string]>
  onChange: (rules: CapabilityRules) => void
  disabled?: boolean
}) {
  const llm: LlmRules = rules.llm ?? {}
  const reasoning = llm.reasoning
  const [advanced, setAdvanced] = useState(false)
  const [advancedText, setAdvancedText] = useState('')
  const [advancedError, setAdvancedError] = useState('')

  function patch(next: Partial<LlmRules>): void {
    onChange({ ...rules, llm: { ...llm, ...next } })
  }

  function patchReasoning(next: Partial<ReasoningRules>): void {
    patch({ reasoning: { ...(reasoning ?? { levels: [], default: 'medium' }), ...next } })
  }

  function applyPreset(id: string): void {
    if (id === 'none') {
      patch({ reasoning: undefined })
      return
    }
    const preset = presets.find(item => item.id === id)
    if (!preset) return
    const fields: Record<string, Record<string, unknown>> = { ...(preset.fields ?? {}) }
    if (preset.off) fields.off = preset.off
    patchReasoning({
      preset: preset.id,
      levels: preset.levels ?? [],
      default: preset.defaultLevel ?? preset.levels?.[0] ?? 'medium',
      defaultEnabled: preset.defaultEnabled === true,
      allowOff: preset.off != null,
      fields,
      target: preset.target ?? 'top',
    })
  }

  const levels = reasoning?.levels ?? []
  const selected = new Set(levels)
  // 已有档位里可能有目录之外的取值：一并渲染，避免"看不见但还存着"。
  const levelOptions = [
    ...reasoningLevels,
    ...levels
      .filter(level => !reasoningLevels.some(([value]) => value === level))
      .map(level => [level, level] as [string, string]),
  ]
  const unknownPreset =
    reasoning?.preset && reasoning.preset !== 'none' && !presets.some(preset => preset.id === reasoning.preset)
      ? reasoning.preset
      : ''
  const selectedPreset = presets.find(preset => preset.id === reasoning?.preset)

  return (
    <>
      <CapSection icon="brain" title="思考">
        <div className="form-grid">
          <Field label="思考适配" span>
            <Select
              value={reasoning?.preset ?? ''}
              items={[
                ...(unknownPreset
                  ? [[unknownPreset, '未匹配（需重新选择）'] as [string, string]]
                  : []),
                ['none', '不声明思考'],
                ...presets
                  .filter(preset => preset.id !== 'none')
                  .map(preset => [preset.id, `${preset.label}（${preset.group}）`] as [string, string]),
              ]}
              disabled={disabled}
              onChange={e => applyPreset(e.target.value)}
            />
            {selectedPreset?.tip ? <div className="cap-empty">{selectedPreset.tip}</div> : null}
          </Field>
          {reasoning ? (
            <>
              <Field label="调用方默认" span>
                <div className="cap-switch-grid">
                  <SwitchRow
                    label="默认开启思考"
                    checked={reasoning.defaultEnabled === true}
                    disabled={disabled}
                    onChange={on => patchReasoning({ defaultEnabled: on })}
                  />
                  <SwitchRow
                    label="允许调用方关闭"
                    checked={reasoning.allowOff === true}
                    disabled={disabled}
                    onChange={on => patchReasoning({ allowOff: on })}
                  />
                </div>
              </Field>
              <Field label="思考档位" span>
                <div className="cap-check-grid">
                  {levelOptions.map(([value, label]) => (
                    <Checkbox
                      key={value}
                      label={label}
                      checked={selected.has(value)}
                      disabled={disabled}
                      onChange={on =>
                        patchReasoning({
                          levels: on
                            ? [...levels, value].filter((item, index, list) => list.indexOf(item) === index)
                            : levels.filter(item => item !== value),
                        })
                      }
                    />
                  ))}
                </div>
              </Field>
              <Field label="默认档位">
                <Select
                  value={reasoning.default ?? ''}
                  items={levels.map(level => {
                    const label = levelOptions.find(([value]) => value === level)?.[1] ?? level
                    return [level, label] as [string, string]
                  })}
                  disabled={disabled || levels.length === 0}
                  onChange={e => patchReasoning({ default: e.target.value })}
                />
              </Field>
            </>
          ) : null}
        </div>
      </CapSection>

      <CapSection icon="activity" title="输入输出">
        <div className="form-grid">
          <Field label="可接收输入" span>
            <div className="cap-check-grid">
              {(['image', 'audio', 'video'] as const).map(key => (
                <Checkbox
                  key={key}
                  label={key === 'image' ? '图片' : key === 'audio' ? '音频' : '视频'}
                  checked={llm.inputs?.[key] === true}
                  disabled={disabled}
                  onChange={on => patch({ inputs: { ...(llm.inputs ?? {}), [key]: on } })}
                />
              ))}
            </div>
          </Field>
          <Field label="单次输出上限">
            <Input
              type="number"
              min={0}
              value={llm.maxOutput ?? ''}
              disabled={disabled}
              onChange={e => patch({ maxOutput: Number(e.target.value) || undefined })}
            />
          </Field>
        </div>
      </CapSection>

      <CapSection
        icon="wrench"
        title="高级"
        action={
          <button
            type="button"
            className="btn btn-sm"
            onClick={() => {
              setAdvancedText(JSON.stringify(reasoning ?? {}, null, 2))
              setAdvancedError('')
              setAdvanced(v => !v)
            }}
          >
            {advanced ? '收起' : '编辑 JSON'}
          </button>
        }
      >
        {advanced ? (
          <Field label="注入字段 JSON" hint={advancedError} hintWarn={Boolean(advancedError)}>
            <Textarea
              className="mono"
              rows={12}
              value={advancedText}
              disabled={disabled}
              onChange={e => setAdvancedText(e.target.value)}
            />
            <button
              type="button"
              className="btn btn-sm"
              disabled={disabled}
              onClick={() => {
                try {
                  const parsed = JSON.parse(advancedText) as ReasoningRules
                  patch({ reasoning: parsed })
                  setAdvancedError('')
                  setAdvanced(false)
                } catch (e) {
                  setAdvancedError(e instanceof Error ? e.message : String(e))
                }
              }}
            >
              应用
            </button>
          </Field>
        ) : (
          <div className="cap-empty">按需修改思考注入的原始 JSON</div>
        )}
      </CapSection>
    </>
  )
}
