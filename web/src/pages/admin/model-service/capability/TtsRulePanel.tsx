import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'
import { SwitchRow } from '@/components/common/SwitchRow'

import { CapSection } from './CapSection'
import { LanguageChips, type LanguageOption } from './LanguageChips'
import { OptionChips } from './OptionChips'
import { VoiceListPanel } from './VoiceListPanel'
import {
  enabledValues,
  type CapabilityRules,
  type NumberRange,
  type TtsRules,
  type VoiceCloneRules,
  type VoiceDesignRules,
} from './rules'

function RangeField({
  label,
  value,
  fallback,
  min,
  max,
  step,
  disabled,
  onChange,
}: {
  label: string
  value?: NumberRange
  fallback: NumberRange
  min: number
  max: number
  step: string
  disabled?: boolean
  onChange: (next: NumberRange) => void
}) {
  const current = value ?? fallback
  return (
    <Field label={label}>
      <div className="cap-range">
        <Input
          className="input"
          type="number"
          step={step}
          min={min}
          aria-label={`${label}下限`}
          value={current.min}
          disabled={disabled}
          onChange={e => onChange({ min: Number(e.target.value), max: current.max })}
        />
        <span className="muted">–</span>
        <Input
          className="input"
          type="number"
          step={step}
          min={min}
          max={max}
          aria-label={`${label}上限`}
          value={current.max}
          disabled={disabled}
          onChange={e => onChange({ min: current.min, max: Number(e.target.value) })}
        />
      </div>
    </Field>
  )
}

export function TtsRulePanel({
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
  const tts: TtsRules = rules.tts ?? { voices: [], formats: [] }
  const design: VoiceDesignRules = tts.voiceDesign ?? { enabled: false }
  const clone: VoiceCloneRules = tts.voiceClone ?? { enabled: false }

  function patch(next: Partial<TtsRules>): void {
    onChange({ ...rules, tts: { ...tts, ...next } })
  }

  function patchDesign(next: Partial<VoiceDesignRules>): void {
    patch({ voiceDesign: { ...design, ...next } })
  }

  function patchClone(next: Partial<VoiceCloneRules>): void {
    patch({ voiceClone: { ...clone, ...next } })
  }

  return (
    <>
      <CapSection icon="mic" title="朗读能力">
        <div className="form-grid">
          <Field label="音色" span>
            <VoiceListPanel
              voices={tts.voices ?? []}
              languages={languages}
              disabled={disabled}
              onChange={voices => patch({ voices })}
            />
          </Field>
          <Field label="输出格式">
            <OptionChips
              values={enabledValues(tts.formats)}
              disabled={disabled}
              onChange={values => patch({ formats: values.map(value => ({ value })) })}
              placeholder="+ 格式，如 mp3"
            />
          </Field>
          <Field label="采样率">
            <OptionChips
              values={enabledValues(tts.sampleRates)}
              disabled={disabled}
              onChange={values => patch({ sampleRates: values.map(value => ({ value })) })}
              placeholder="+ 采样率，如 24000"
            />
          </Field>
          <Field label="支持语种">
            <LanguageChips
              options={tts.languages ?? []}
              languages={languages}
              disabled={disabled}
              onChange={next => patch({ languages: next })}
            />
          </Field>
          <Field label="情绪方式">
            <OptionChips
              values={enabledValues(tts.emotionModes)}
              disabled={disabled}
              onChange={values => patch({ emotionModes: values.map(value => ({ value })) })}
              placeholder="+ 情绪方式，如 text"
            />
          </Field>
        </div>
        <div className="cap-switch-grid">
          <SwitchRow
            label="风格指令（instruction）"
            checked={tts.instruction === true}
            disabled={disabled}
            onChange={on => patch({ instruction: on })}
          />
          <SwitchRow
            label="SSML"
            checked={tts.ssml === true}
            disabled={disabled}
            onChange={on => patch({ ssml: on })}
          />
        </div>
        {tts.instruction ? (
          <Field label="指令长度上限">
            <Input
              className="input"
              type="number"
              min={0}
              value={tts.instructionMaxChars ?? 0}
              disabled={disabled}
              onChange={e => patch({ instructionMaxChars: Number(e.target.value) })}
            />
          </Field>
        ) : null}
      </CapSection>

      <CapSection icon="gauge" title="语速 / 音高 / 音量">
        <div className="form-grid">
          <RangeField
            label="语速区间"
            value={tts.speedRange}
            fallback={{ min: 0.5, max: 2 }}
            min={0.1}
            max={10}
            step="0.1"
            disabled={disabled}
            onChange={speedRange => patch({ speedRange })}
          />
          <RangeField
            label="音高区间"
            value={tts.pitchRange}
            fallback={{ min: 0.5, max: 2 }}
            min={0.1}
            max={10}
            step="0.1"
            disabled={disabled}
            onChange={pitchRange => patch({ pitchRange })}
          />
          <RangeField
            label="音量区间"
            value={tts.volumeRange}
            fallback={{ min: 0, max: 100 }}
            min={0}
            max={100}
            step="1"
            disabled={disabled}
            onChange={volumeRange => patch({ volumeRange })}
          />
        </div>
      </CapSection>

      <CapSection icon="spark" title="音色设计">
        <div className="cap-switch-grid">
          <SwitchRow
            label="支持音色设计"
            checked={design.enabled === true}
            disabled={disabled}
            onChange={on => patchDesign({ enabled: on })}
          />
        </div>
        {design.enabled ? (
          <div className="form-grid">
            <Field label="描述长度上限">
              <Input
                className="input"
                type="number"
                min={1}
                value={design.maxPromptChars ?? 500}
                disabled={disabled}
                onChange={e => patchDesign({ maxPromptChars: Number(e.target.value) })}
              />
            </Field>
            <Field label="试听文本下限">
              <Input
                className="input"
                type="number"
                min={0}
                value={design.minPreviewChars ?? 15}
                disabled={disabled}
                onChange={e => patchDesign({ minPreviewChars: Number(e.target.value) })}
              />
            </Field>
            <Field label="试听文本上限">
              <Input
                className="input"
                type="number"
                min={0}
                value={design.maxPreviewChars ?? 200}
                disabled={disabled}
                onChange={e => patchDesign({ maxPreviewChars: Number(e.target.value) })}
              />
            </Field>
            <Field label="设计语种" span>
              <LanguageChips
                options={design.languages ?? []}
                languages={languages}
                disabled={disabled}
                onChange={next => patchDesign({ languages: next })}
              />
            </Field>
            <Field label="预览格式" span>
              <OptionChips
                values={enabledValues(design.previewFormats)}
                disabled={disabled}
                onChange={values => patchDesign({ previewFormats: values.map(value => ({ value })) })}
                placeholder="+ 格式，如 mp3"
              />
            </Field>
            <Field label="预览采样率" span>
              <OptionChips
                values={enabledValues(design.sampleRates)}
                disabled={disabled}
                onChange={values => patchDesign({ sampleRates: values.map(value => ({ value })) })}
                placeholder="+ 采样率，如 24000"
              />
            </Field>
          </div>
        ) : null}
      </CapSection>

      <CapSection icon="mic" title="音色复刻">
        <div className="cap-switch-grid">
          <SwitchRow
            label="支持音色复刻"
            checked={clone.enabled === true}
            disabled={disabled}
            onChange={on => patchClone({ enabled: on })}
          />
          <SwitchRow
            label="支持更新参考音频"
            checked={clone.update === true}
            disabled={disabled || !clone.enabled}
            onChange={on => patchClone({ update: on })}
          />
          <SwitchRow
            label="支持预处理"
            checked={clone.enablePreprocess === true}
            disabled={disabled || !clone.enabled}
            onChange={on => patchClone({ enablePreprocess: on })}
          />
          <SwitchRow
            label="支持音量归一化"
            checked={clone.enableVolumeNormalization === true}
            disabled={disabled || !clone.enabled}
            onChange={on => patchClone({ enableVolumeNormalization: on })}
          />
        </div>
        {clone.enabled ? (
          <div className="form-grid">
            <Field label="参考音频最短时长（秒）">
              <Input
                className="input"
                type="number"
                min={0}
                step="0.5"
                value={clone.minAudioSeconds ?? 3}
                disabled={disabled}
                onChange={e => patchClone({ minAudioSeconds: Number(e.target.value) })}
              />
            </Field>
            <Field label="参考音频最长时长（秒）">
              <Input
                className="input"
                type="number"
                min={0}
                step="0.5"
                value={clone.maxAudioSeconds ?? 30}
                disabled={disabled}
                onChange={e => patchClone({ maxAudioSeconds: Number(e.target.value) })}
              />
            </Field>
            <Field label="参考音频大小上限（字节）">
              <Input
                className="input"
                type="number"
                min={0}
                value={clone.maxAudioBytes ?? 10485760}
                disabled={disabled}
                onChange={e => patchClone({ maxAudioBytes: Number(e.target.value) })}
              />
            </Field>
            <Field label="参考音频格式" span>
              <OptionChips
                values={enabledValues(clone.audioFormats)}
                disabled={disabled}
                onChange={values => patchClone({ audioFormats: values.map(value => ({ value })) })}
                placeholder="+ 格式，如 mp3"
              />
            </Field>
            <Field label="复刻语种" span>
              <LanguageChips
                options={clone.languages ?? []}
                languages={languages}
                disabled={disabled}
                onChange={next => patchClone({ languages: next })}
              />
            </Field>
          </div>
        ) : null}
      </CapSection>
    </>
  )
}
