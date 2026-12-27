import { useEffect, useMemo, useState } from 'react'
import { toast } from 'sonner'

import { Checkbox } from '@/components/common/Checkbox'
import { Input } from '@/components/common/Input'
import { Select } from '@/components/common/Select'

import { languageLabel, type LanguageOption } from './LanguageChips'
import type { VoiceOption } from './rules'

const PAGE_SIZE = 60

const GENDER_LABEL: Record<string, string> = {
  female: '女声',
  male: '男声',
  child: '童声',
  unknown: '未知',
}

const SOURCE_LABEL: Record<string, string> = {
  system: '系统音色',
  base: '基础音色',
}

function isEnabled(voice: VoiceOption): boolean {
  return voice.enabled !== false
}

/** 自定义音色（管理台手工追加，无目录元数据）允许移除。 */
function isCustomVoice(voice: VoiceOption): boolean {
  return !voice.source && !voice.category
}

function metaText(voice: VoiceOption, languages: readonly LanguageOption[]): string {
  const parts: string[] = []
  if (voice.gender) parts.push(GENDER_LABEL[voice.gender] ?? voice.gender)
  if (voice.age) parts.push(`${voice.age} 岁`)
  if (voice.category) parts.push(voice.category)
  if (voice.source) parts.push(SOURCE_LABEL[voice.source] ?? voice.source)
  if (voice.languages?.length) {
    parts.push(voice.languages.map(lang => lang.label || languageLabel(lang.value, languages)).join(' / '))
  }
  return parts.join(' · ')
}

function matchesKeyword(voice: VoiceOption, keyword: string, languages: readonly LanguageOption[]): boolean {
  if (!keyword) return true
  const haystack = [
    voice.value,
    voice.label,
    voice.category,
    voice.description,
    voice.source,
    ...(voice.traits ?? []),
    ...(voice.scenes ?? []),
    ...(voice.languages ?? []).flatMap(lang => [lang.value, lang.label ?? '', languageLabel(lang.value, languages)]),
  ]
    .filter(Boolean)
    .join(' ')
    .toLowerCase()
  return haystack.includes(keyword)
}

/** TTS 音色列表：搜索 / 分组 / 启停 / 只读元数据 / 追加自定义音色；保存时保留每一项全部字段。 */
export function VoiceListPanel({
  voices,
  languages = [],
  onChange,
  disabled,
}: {
  voices: VoiceOption[]
  languages?: readonly LanguageOption[]
  onChange: (voices: VoiceOption[]) => void
  disabled?: boolean
}) {
  const [keyword, setKeyword] = useState('')
  const [category, setCategory] = useState('')
  const [status, setStatus] = useState('')
  const [limit, setLimit] = useState(PAGE_SIZE)
  const [draftValue, setDraftValue] = useState('')
  const [draftLabel, setDraftLabel] = useState('')
  const [addError, setAddError] = useState('')

  useEffect(() => {
    setLimit(PAGE_SIZE)
  }, [keyword, category, status])

  const categories = useMemo(() => {
    const set = new Set<string>()
    for (const voice of voices) {
      if (voice.category) set.add(voice.category)
    }
    return [...set]
  }, [voices])

  const enabledCount = useMemo(() => voices.filter(isEnabled).length, [voices])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    return voices
      .map((voice, index) => ({ voice, index }))
      .filter(({ voice }) => {
        if (category && voice.category !== category) return false
        if (status === 'on' && !isEnabled(voice)) return false
        if (status === 'off' && isEnabled(voice)) return false
        return matchesKeyword(voice, kw, languages)
      })
  }, [voices, keyword, category, status, languages])

  const visible = filtered.slice(0, limit)

  function toggle(index: number, next: boolean): void {
    const target = voices[index]
    if (!target) return
    if (!next && isEnabled(target) && enabledCount <= 1) {
      toast.warning('至少保留一个启用音色')
      return
    }
    onChange(
      voices.map((voice, i) => {
        if (i !== index) return voice
        const updated: VoiceOption = { ...voice }
        if (next) delete updated.enabled
        else updated.enabled = false
        return updated
      }),
    )
  }

  function remove(index: number): void {
    onChange(voices.filter((_, i) => i !== index))
  }

  function addCustom(): void {
    const value = draftValue.trim()
    const label = draftLabel.trim()
    if (!value) {
      setAddError('请填写音色值')
      return
    }
    if (voices.some(voice => voice.value === value)) {
      setAddError(`音色值「${value}」已存在`)
      return
    }
    onChange([...voices, { value, ...(label ? { label } : {}) }])
    setDraftValue('')
    setDraftLabel('')
    setAddError('')
    toast.success('已添加自定义音色（尚未保存）')
  }

  return (
    <div className="cap-voices">
      <div className="cap-voices__bar">
        <Input
          className="input cap-voices__search"
          value={keyword}
          placeholder="搜索音色名称、描述、场景、语种或 value"
          disabled={disabled}
          onChange={event => setKeyword(event.target.value)}
        />
        <Select
          className="input cap-voices__select"
          value={category}
          allLabel="全部分组"
          items={categories.map(item => [item, item] as [string, string])}
          disabled={disabled}
          onChange={event => setCategory(event.target.value)}
        />
        <Select
          className="input cap-voices__select"
          value={status}
          allLabel="全部状态"
          items={[
            ['on', '已启用'],
            ['off', '已停用'],
          ]}
          disabled={disabled}
          onChange={event => setStatus(event.target.value)}
        />
        <span className="cap-voices__stat">
          共 {voices.length} 个 · 启用 {enabledCount}
        </span>
      </div>

      <div className="cap-voices__list">
        {visible.length === 0 ? (
          <div className="cap-voices__empty">没有匹配的音色</div>
        ) : (
          visible.map(({ voice, index }, position) => {
            const group = voice.category || '自定义音色'
            const prevGroup =
              position > 0
                ? visible[position - 1].voice.category || '自定义音色'
                : undefined
            const meta = metaText(voice, languages)
            const onlyEnabled = isEnabled(voice) && enabledCount <= 1
            const traitLine = [
              voice.traits?.length ? `特质：${voice.traits.join('、')}` : '',
              voice.scenes?.length ? `场景：${voice.scenes.join('、')}` : '',
            ]
              .filter(Boolean)
              .join(' · ')
            return (
              <div key={`${voice.value}-${index}`}>
                {group !== prevGroup ? <div className="cap-voices__group">{group}</div> : null}
                <div className="cap-voice">
                  <Checkbox
                    checked={isEnabled(voice)}
                    disabled={disabled || onlyEnabled}
                    ariaLabel={`启用音色 ${voice.label || voice.value}`}
                    onChange={checked => toggle(index, checked)}
                  />
                  <div className="cap-voice__main">
                    <div className="cap-voice__title">
                      <span className="cap-voice__label">{voice.label || voice.value}</span>
                      <code className="cap-voice__value">{voice.value}</code>
                      {isCustomVoice(voice) ? (
                        <button
                          type="button"
                          className="cap-voice__del"
                          disabled={disabled}
                          onClick={() => remove(index)}
                        >
                          移除
                        </button>
                      ) : null}
                    </div>
                    {meta ? <div className="cap-voice__meta">{meta}</div> : null}
                    {voice.description ? <div className="cap-voice__desc">{voice.description}</div> : null}
                    {traitLine ? <div className="cap-voice__desc">{traitLine}</div> : null}
                  </div>
                </div>
              </div>
            )
          })
        )}
      </div>

      {filtered.length > visible.length ? (
        <button
          type="button"
          className="btn cap-voices__more"
          disabled={disabled}
          onClick={() => setLimit(current => current + PAGE_SIZE)}
        >
          加载更多（剩余 {filtered.length - visible.length} 个）
        </button>
      ) : null}

      <div className="cap-voices__add">
        <Input
          className="input"
          value={draftValue}
          placeholder="自定义音色值（上游 voice）"
          disabled={disabled}
          onChange={event => {
            setDraftValue(event.target.value)
            setAddError('')
          }}
        />
        <Input
          className="input"
          value={draftLabel}
          placeholder="中文名称（可选）"
          disabled={disabled}
          onChange={event => setDraftLabel(event.target.value)}
        />
        <button
          type="button"
          className="btn"
          disabled={disabled || !draftValue.trim()}
          onClick={addCustom}
        >
          添加音色
        </button>
      </div>
      {addError ? <div className="cap-warn">{addError}</div> : null}
    </div>
  )
}
