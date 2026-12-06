import { Field } from '@/components/common/Field'
import { Input } from '@/components/common/Input'
import { SwitchRow } from '@/components/common/SwitchRow'

import { CapSection } from './CapSection'
import type { CapabilityRules, MusicRules } from './rules'

export function MusicRulePanel({
  rules,
  onChange,
  disabled,
}: {
  rules: CapabilityRules
  onChange: (rules: CapabilityRules) => void
  disabled?: boolean
}) {
  const music: MusicRules = rules.music ?? {}
  const canGenerate = music.generate !== false

  function patch(next: Partial<MusicRules>): void {
    onChange({ ...rules, music: { ...music, ...next } })
  }

  return (
    <>
      <CapSection icon="music" title="音乐能力">
        <div className="cap-switch-grid">
          <SwitchRow
            label="可作曲（music.generate）"
            checked={canGenerate}
            disabled={disabled}
            onChange={on =>
              patch({
                generate: on,
                ...(on ? {} : { customMode: false, instrumental: false }),
              })
            }
          />
          <SwitchRow
            label="可写词（lyrics.generate）"
            checked={music.lyrics === true}
            disabled={disabled}
            onChange={on => patch({ lyrics: on })}
          />
          <SwitchRow
            label="自定义歌词模式"
            checked={music.customMode === true}
            disabled={disabled || !canGenerate}
            onChange={on => patch({ customMode: on })}
          />
          <SwitchRow
            label="支持纯音乐"
            checked={music.instrumental === true}
            disabled={disabled || !canGenerate}
            onChange={on => patch({ instrumental: on })}
          />
        </div>
      </CapSection>

      <CapSection icon="link" title="上游字段">
        <Field label="上游版本字段">
          <Input
            value={music.modelVersion ?? ''}
            disabled={disabled}
            onChange={e => patch({ modelVersion: e.target.value })}
          />
        </Field>
      </CapSection>
    </>
  )
}
