import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { LanguageChips, type LanguageOption } from '@/pages/admin/model-service/capability/LanguageChips'

afterEach(() => cleanup())

const languages: LanguageOption[] = [
  { value: 'zh', label: '中文（普通话）' },
  { value: 'zh-yue', label: '广东话' },
  { value: 'en', label: '英语' },
]

describe('LanguageChips', () => {
  it('已选语种显示中文名并支持删除', () => {
    const onChange = vi.fn()
    render(
      <LanguageChips
        options={[{ value: 'zh-yue' }]}
        languages={languages}
        onChange={onChange}
      />,
    )
    const chip = screen.getByTitle('广东话 · zh-yue')
    expect(chip).toHaveTextContent('广东话')
    fireEvent.click(screen.getByLabelText('删除 广东话'))
    expect(onChange).toHaveBeenCalledWith([])
  })

  it('支持按中文名搜索添加并写入 label', () => {
    const onChange = vi.fn()
    render(<LanguageChips options={[]} languages={languages} onChange={onChange} />)
    const input = screen.getByPlaceholderText('搜索或输入语种，如 中文 / zh')
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: '英' } })
    expect(screen.getByText('英语')).toBeInTheDocument()
    fireEvent.mouseDown(screen.getByRole('option'))
    expect(onChange).toHaveBeenCalledWith([{ value: 'en', label: '英语' }])
  })

  it('支持按代码添加并保留未知自定义代码', () => {
    const onChange = vi.fn()
    render(<LanguageChips options={[]} languages={languages} onChange={onChange} />)
    const input = screen.getByPlaceholderText('搜索或输入语种，如 中文 / zh')
    fireEvent.change(input, { target: { value: 'custom-code' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(onChange).toHaveBeenCalledWith([{ value: 'custom-code', label: 'custom-code' }])
  })
})
