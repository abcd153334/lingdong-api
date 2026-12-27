import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'
import { SwitchRow } from '@/components/common/SwitchRow'

import { CapSection } from './CapSection'
import { LanguageChips, type LanguageOption } from './LanguageChips'
import { OptionChips } from './OptionChips'
import { enabledValues, type AsrRules, type CapabilityRules } from './rules'

export function AsrRulePanel({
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
  const asr: AsrRules = rules.asr ?? { responseFormats: [] }

  function patch(next: Partial<AsrRules>): void {
    onChange({ ...rules, asr: { ...asr, ...next } })
  }

  return (
    <>
      <CapSection icon="mic" title="语音识别能力">
        <div className="form-grid">
          <Field label="支持语种" span>
            <LanguageChips
              options={asr.languages ?? []}
              languages={languages}
              disabled={disabled}
              onChange={next => patch({ languages: next })}
            />
          </Field>
          <Field label="音频格式" span>
            <OptionChips
              values={enabledValues(asr.formats)}
              disabled={disabled}
              onChange={values => patch({ formats: values.map(value => ({ value })) })}
              placeholder="+ 格式，如 mp3"
            />
          </Field>
          <Field label="响应格式" span>
            <OptionChips
              values={enabledValues(asr.responseFormats)}
              disabled={disabled}
              onChange={values => patch({ responseFormats: values.map(value => ({ value })) })}
              placeholder="+ 格式，如 json"
            />
          </Field>
          <Field label="时间戳粒度" span>
            <OptionChips
              values={enabledValues(asr.timestampGranularities)}
              disabled={disabled}
              onChange={values =>
                patch({ timestampGranularities: values.map(value => ({ value })) })
              }
              placeholder="+ 粒度，如 segment"
            />
          </Field>
          <Field label="最大音频时长（秒）">
            <Input
              className="input"
              type="number"
              min={0}
              value={asr.maxAudioSeconds ?? 0}
              disabled={disabled}
              onChange={e => patch({ maxAudioSeconds: Number(e.target.value) })}
            />
          </Field>
          <Field label="最大文件大小（字节）">
            <Input
              className="input"
              type="number"
              min={0}
              value={asr.maxFileBytes ?? 0}
              disabled={disabled}
              onChange={e => patch({ maxFileBytes: Number(e.target.value) })}
            />
          </Field>
          <Field label="语种提示上限">
            <Input
              className="input"
              type="number"
              min={0}
              value={asr.maxLanguageHints ?? 0}
              disabled={disabled}
              onChange={e => patch({ maxLanguageHints: Number(e.target.value) })}
            />
          </Field>
        </div>
        <div className="cap-switch-grid">
          <SwitchRow
            label="说话人分离"
            checked={asr.speakerDiarization === true}
            disabled={disabled}
            onChange={on => patch({ speakerDiarization: on })}
          />
          <SwitchRow
            label="热词"
            checked={asr.vocabulary === true}
            disabled={disabled}
            onChange={on => patch({ vocabulary: on })}
          />
          <SwitchRow
            label="保留方言"
            checked={asr.keepDialect === true}
            disabled={disabled}
            onChange={on => patch({ keepDialect: on })}
          />
          <SwitchRow
            label="语音翻译"
            checked={asr.translate === true}
            disabled={disabled}
            onChange={on => patch({ translate: on })}
          />
          <SwitchRow
            label="支持音频 URL"
            checked={asr.audioUrl === true}
            disabled={disabled}
            onChange={on => patch({ audioUrl: on })}
          />
        </div>
      </CapSection>
    </>
  )
}
