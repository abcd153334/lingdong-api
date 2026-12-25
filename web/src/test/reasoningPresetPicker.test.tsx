import { useState } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import { LlmRulePanel } from '@/pages/admin/model-service/capability/LlmRulePanel'
import { ReasoningPresetPicker } from '@/pages/admin/model-service/capability/ReasoningPresetPicker'
import type { ReasoningPreset } from '@/pages/admin/model-service/contract/api'
import type { CapabilityRules } from '@/pages/admin/model-service/capability/rules'

const PRESETS: ReasoningPreset[] = [
  {
    id: 'effort-5',
    label: '五档推理强度（不可关闭）',
    group: '通用推理强度（reasoning_effort）',
    description: '顶层 reasoning_effort 五档',
    tip: '适用：GPT-6.2 Sol、Kimi K3.2。始终思考，不可关闭。',
    levels: ['low', 'medium', 'high'],
    fields: {
      low: { reasoning_effort: 'low' },
      medium: { reasoning_effort: 'medium' },
      high: { reasoning_effort: 'high' },
    },
    off: null,
    target: 'top',
    defaultLevel: 'medium',
    defaultEnabled: true,
    toggleOnly: false,
  },
  {
    id: 'switch-thinking',
    label: '仅思考开关（可关闭）',
    group: '仅思考开关',
    description: 'thinking.type 开关',
    tip: '适用：GLM-5 / GLM-5.1。只有 thinking.type 开/关。',
    levels: ['low'],
    fields: { low: { thinking: { type: 'enabled' } } },
    off: { thinking: { type: 'disabled' } },
    target: 'top',
    defaultLevel: 'low',
    defaultEnabled: false,
    toggleOnly: true,
  },
  {
    id: 'none',
    label: '不声明思考（清除配置）',
    group: '其他',
    description: '',
    tip: '不声明任何思考参数，请求不携带思考字段；适用于没有思考旋钮的模型。',
  },
]

const LEVELS: Array<[string, string]> = [
  ['low', '低'],
  ['medium', '中'],
  ['high', '高'],
]

function Harness({
  initial,
  onChange,
}: {
  initial?: CapabilityRules
  onChange: (rules: CapabilityRules) => void
}) {
  const [rules, setRules] = useState<CapabilityRules>(initial ?? { kind: 'llm' })
  return (
    <LlmRulePanel
      rules={rules}
      presets={PRESETS}
      reasoningLevels={LEVELS}
      onChange={next => {
        onChange(next)
        setRules(next)
      }}
    />
  )
}

describe('LlmRulePanel · 思考适配选择器', () => {
  it('触发器与 Field label 关联，展开后按分组展示选项', () => {
    render(<Harness onChange={vi.fn()} />)

    const trigger = screen.getByRole('combobox', { name: /思考适配/ })
    const label = screen.getByText('思考适配').closest('label')
    expect(trigger.id).toBeTruthy()
    expect(label).toHaveAttribute('for', trigger.id)
    expect(trigger).toHaveTextContent('不声明思考（清除配置）')

    fireEvent.click(trigger)
    expect(screen.getByRole('listbox', { name: '思考适配' })).toBeInTheDocument()
    expect(screen.getByText('通用推理强度（reasoning_effort）')).toBeInTheDocument()
    expect(screen.getByText('仅思考开关')).toBeInTheDocument()
    expect(screen.getByText('其他')).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '五档推理强度（不可关闭）' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '仅思考开关（可关闭）' })).toBeInTheDocument()
  })

  it('悬停选项显示目录说明，移出后隐藏', () => {
    render(<Harness onChange={vi.fn()} />)

    fireEvent.click(screen.getByRole('combobox', { name: /思考适配/ }))
    const option = screen.getByRole('option', { name: '五档推理强度（不可关闭）' })

    fireEvent.pointerOver(option)
    const tooltip = screen.getByRole('tooltip')
    expect(tooltip).toHaveTextContent('五档推理强度（不可关闭）')
    expect(tooltip).toHaveTextContent('适用：GPT-6.2 Sol、Kimi K3.2。始终思考，不可关闭。')

    fireEvent.pointerOut(option)
    expect(screen.queryByRole('tooltip')).toBeNull()
  })

  it('选择预设写入与原 applyPreset 一致的规则字段', () => {
    const onChange = vi.fn()
    render(<Harness onChange={onChange} />)

    fireEvent.click(screen.getByRole('combobox', { name: /思考适配/ }))
    fireEvent.click(screen.getByRole('option', { name: '五档推理强度（不可关闭）' }))

    expect(onChange).toHaveBeenCalledTimes(1)
    expect(onChange.mock.calls[0][0].llm.reasoning).toEqual({
      preset: 'effort-5',
      levels: ['low', 'medium', 'high'],
      default: 'medium',
      defaultEnabled: true,
      allowOff: false,
      fields: PRESETS[0].fields,
      target: 'top',
    })
    expect(screen.getByRole('combobox', { name: /思考适配/ })).toHaveTextContent(
      '五档推理强度（不可关闭）',
    )
    expect(screen.queryByRole('listbox')).toBeNull()
  })

  it('选择不声明思考清除 reasoning', () => {
    const onChange = vi.fn()
    render(
      <Harness
        initial={{
          kind: 'llm',
          llm: {
            reasoning: {
              preset: 'effort-5',
              levels: ['low', 'medium', 'high'],
              default: 'medium',
            },
          },
        }}
        onChange={onChange}
      />,
    )

    fireEvent.click(screen.getByRole('combobox', { name: /思考适配/ }))
    fireEvent.click(screen.getByRole('option', { name: '不声明思考（清除配置）' }))

    expect(onChange).toHaveBeenCalledTimes(1)
    expect(onChange.mock.calls[0][0].llm.reasoning).toBeUndefined()
  })

  it('目录中不存在的预设显示未匹配文案', () => {
    render(
      <LlmRulePanel
        rules={{
          kind: 'llm',
          llm: { reasoning: { preset: 'legacy-unknown', levels: ['low'], default: 'low' } },
        }}
        presets={PRESETS}
        reasoningLevels={LEVELS}
        onChange={vi.fn()}
      />,
    )

    expect(screen.getByRole('combobox', { name: /思考适配/ })).toHaveTextContent(
      '未匹配（需重新选择）',
    )
  })
})

describe('ReasoningPresetPicker · 交互细节', () => {
  it('悬停触发器显示当前预设说明', () => {
    render(
      <ReasoningPresetPicker value="effort-5" presets={PRESETS} onChange={vi.fn()} />,
    )

    const trigger = screen.getByRole('combobox', { name: /思考适配/ })
    fireEvent.pointerOver(trigger)
    expect(screen.getByRole('tooltip')).toHaveTextContent(
      '适用：GPT-6.2 Sol、Kimi K3.2。始终思考，不可关闭。',
    )

    fireEvent.pointerOut(trigger)
    expect(screen.queryByRole('tooltip')).toBeNull()
  })

  it('键盘可导航、查看提示、提交与 Esc 关闭且不冒泡', () => {
    const onChange = vi.fn()
    const parentKeyDown = vi.fn()
    render(
      <div onKeyDown={parentKeyDown}>
        <ReasoningPresetPicker value="effort-5" presets={PRESETS} onChange={onChange} />
      </div>,
    )

    const trigger = screen.getByRole('combobox', { name: /思考适配/ })
    trigger.focus()
    fireEvent.keyDown(trigger, { key: 'ArrowDown' })
    expect(screen.getByRole('listbox')).toBeInTheDocument()

    fireEvent.keyDown(trigger, { key: 'ArrowDown' })
    expect(screen.getByRole('tooltip')).toHaveTextContent('仅思考开关（可关闭）')

    fireEvent.keyDown(trigger, { key: 'Enter' })
    expect(onChange).toHaveBeenCalledWith('switch-thinking')
    expect(screen.queryByRole('listbox')).toBeNull()

    fireEvent.keyDown(trigger, { key: 'ArrowDown' })
    parentKeyDown.mockClear()
    fireEvent.keyDown(trigger, { key: 'Escape' })
    expect(screen.queryByRole('listbox')).toBeNull()
    expect(parentKeyDown).not.toHaveBeenCalled()
  })

  it('禁用时不可打开，外部置为禁用后关闭已打开面板', () => {
    const { rerender } = render(
      <ReasoningPresetPicker value="effort-5" presets={PRESETS} onChange={vi.fn()} />,
    )
    const trigger = screen.getByRole('combobox', { name: /思考适配/ })
    fireEvent.click(trigger)
    expect(screen.getByRole('listbox')).toBeInTheDocument()

    rerender(
      <ReasoningPresetPicker value="effort-5" presets={PRESETS} onChange={vi.fn()} disabled />,
    )
    expect(screen.getByRole('combobox', { name: /思考适配/ })).toBeDisabled()
    expect(screen.queryByRole('listbox')).toBeNull()
  })
})
