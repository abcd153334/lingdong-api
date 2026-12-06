import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'

import { CapSection } from './CapSection'
import { OptionChips } from './OptionChips'
import { enabledValues, type CapabilityRules, type TtsRules } from './rules'

export function TtsRulePanel({
  rules,
  onChange,
  disabled,
}: {
  rules: CapabilityRules
  onChange: (rules: CapabilityRules) => void
  disabled?: boolean
}) {
  const tts: TtsRules = rules.tts ?? { voices: [], formats: [] }

  function patch(next: Partial<TtsRules>): void {
    onChange({ ...rules, tts: { ...tts, ...next } })
  }

  return (
    <>
      <CapSection icon="mic" title="朗读能力">
        <div className="form-grid">
          <Field label="音色" span>
            <OptionChips
              values={enabledValues(tts.voices)}
              disabled={disabled}
              onChange={values => patch({ voices: values.map(value => ({ value })) })}
              placeholder="+ 音色，如 alloy"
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
          <Field label="情绪方式">
            <OptionChips
              values={enabledValues(tts.emotionModes)}
              disabled={disabled}
              onChange={values => patch({ emotionModes: values.map(value => ({ value })) })}
              placeholder="+ 情绪方式，如 text"
            />
          </Field>
        </div>
      </CapSection>

      <CapSection icon="gauge" title="语速区间">
        <Field label="允许的倍速">
          <div className="cap-range">
            <Input
              className="input"
              type="number"
              step="0.1"
              min={0.1}
              aria-label="语速下限"
              value={tts.speedRange?.min ?? 0.5}
              disabled={disabled}
              onChange={e =>
                patch({ speedRange: { min: Number(e.target.value), max: tts.speedRange?.max ?? 2 } })
              }
            />
            <span className="muted">–</span>
            <Input
              className="input"
              type="number"
              step="0.1"
              min={0.1}
              aria-label="语速上限"
              value={tts.speedRange?.max ?? 2}
              disabled={disabled}
              onChange={e =>
                patch({ speedRange: { min: tts.speedRange?.min ?? 0.5, max: Number(e.target.value) } })
              }
            />
          </div>
        </Field>
      </CapSection>
    </>
  )
}
