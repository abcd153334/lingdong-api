import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { VoiceListPanel } from '@/pages/admin/model-service/capability/VoiceListPanel'
import type { VoiceOption } from '@/pages/admin/model-service/capability/rules'

afterEach(() => {
  cleanup()
})

const voices: VoiceOption[] = [
  {
    value: 'longanlingxin_v3.1',
    label: '龙安灵心·旗舰多语种女声',
    gender: 'female',
    category: '旗舰',
    source: 'system',
    features: { ssml: true, instruction: true, timestamp: true },
    previews: [{ label: '试听1', url: 'https://example.com/a.wav' }],
  },
  {
    value: 'yuxiaoyun_v3.1',
    label: '于小云·元气亲切女声',
    gender: 'female',
    category: '精品中文',
    source: 'system',
    traits: ['元气', '亲切'],
  },
]

describe('VoiceListPanel', () => {
  it('启停音色时保留全部元数据', () => {
    const onChange = vi.fn()
    render(<VoiceListPanel voices={voices} onChange={onChange} />)
    fireEvent.click(screen.getByLabelText('启用音色 龙安灵心·旗舰多语种女声'))
    expect(onChange).toHaveBeenCalledTimes(1)
    const next = onChange.mock.calls[0][0] as VoiceOption[]
    expect(next[0]).toEqual({ ...voices[0], enabled: false })
    expect(next[1]).toEqual(voices[1])
  })

  it('最后一个启用音色不可停用', () => {
    const onChange = vi.fn()
    const only: VoiceOption[] = [{ ...voices[0], enabled: false }, voices[1]]
    render(<VoiceListPanel voices={only} onChange={onChange} />)
    expect(screen.getByLabelText('启用音色 于小云·元气亲切女声')).toBeDisabled()
  })

  it('搜索过滤并追加自定义音色', () => {
    const onChange = vi.fn()
    render(<VoiceListPanel voices={voices} onChange={onChange} />)
    fireEvent.change(screen.getByPlaceholderText('搜索音色名称、描述、场景、语种或 value'), {
      target: { value: '元气' },
    })
    expect(screen.queryByText('龙安灵心·旗舰多语种女声')).toBeNull()
    expect(screen.getByText('于小云·元气亲切女声')).toBeInTheDocument()
    fireEvent.change(screen.getByPlaceholderText('自定义音色值（上游 voice）'), {
      target: { value: 'my_voice' },
    })
    fireEvent.change(screen.getByPlaceholderText('中文名称（可选）'), {
      target: { value: '我的音色' },
    })
    fireEvent.click(screen.getByText('添加音色'))
    expect(onChange).toHaveBeenCalledWith([...voices, { value: 'my_voice', label: '我的音色' }])
  })
})
