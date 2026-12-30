import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'
import { SwitchRow } from '@/components/common/SwitchRow'

import { CapSection } from './CapSection'
import { LanguageChips, type LanguageOption } from './LanguageChips'
import { OptionChips } from './OptionChips'
import { enabledValues, type AudioCaptionRules, type CapabilityRules } from './rules'

export function AudioCaptionRulePanel({
  rules,
  languages = [],
  onChange,
  disabled,
}: {
  rules: CapabilityRules
  languages?: readonly LanguageOption[]
  onChange: (rules: CapabilityRules) => void
  disabled?: boolean
}) {
  const caption: AudioCaptionRules = rules.audioCaption ?? {}

  function patch(next: Partial<AudioCaptionRules>): void {
    onChange({ ...rules, audioCaption: { ...caption, ...next } })
  }

  return (
    <>
      <CapSection icon="mic" title="结构化音频标注能力">
        <div className="form-grid">
          <Field label="支持语种" span>
            <LanguageChips
              options={caption.languages ?? []}
              languages={languages}
              disabled={disabled}
              onChange={next => patch({ languages: next })}
            />
          </Field>
          <Field label="音频格式" span>
            <OptionChips
              values={enabledValues(caption.formats)}
              disabled={disabled}
              onChange={values => patch({ formats: values.map(value => ({ value })) })}
              placeholder="+ 格式，如 mp3"
            />
          </Field>
          <Field label="最大音频时长（秒）">
            <Input
              className="input"
              type="number"
              min={0}
              value={caption.maxAudioSeconds ?? 0}
              disabled={disabled}
              onChange={e => patch({ maxAudioSeconds: Number(e.target.value) })}
            />
          </Field>
          <Field label="最大文件大小（字节）">
            <Input
              className="input"
              type="number"
              min={0}
              value={caption.maxFileBytes ?? 0}
              disabled={disabled}
              onChange={e => patch({ maxFileBytes: Number(e.target.value) })}
            />
          </Field>
          <Field label="最多说话人数">
            <Input
              className="input"
              type="number"
              min={0}
              value={caption.maxSpeakers ?? 0}
              disabled={disabled}
              onChange={e => patch({ maxSpeakers: Number(e.target.value) })}
            />
          </Field>
          <Field label="语种提示上限">
            <Input
              className="input"
              type="number"
              min={0}
              value={caption.maxLanguageHints ?? 0}
              disabled={disabled}
              onChange={e => patch({ maxLanguageHints: Number(e.target.value) })}
            />
          </Field>
        </div>
        <div className="cap-switch-grid">
          <SwitchRow
            label="异步任务"
            checked={caption.async === true}
            disabled={disabled}
            onChange={on => patch({ async: on })}
          />
          <SwitchRow
            label="支持音轨分离"
            checked={caption.audioSeparation === true}
            disabled={disabled}
            onChange={on => patch({ audioSeparation: on })}
          />
          <SwitchRow
            label="支持音频 URL"
            checked={caption.audioUrl === true}
            disabled={disabled}
            onChange={on => patch({ audioUrl: on })}
          />
        </div>
      </CapSection>
    </>
  )
}
