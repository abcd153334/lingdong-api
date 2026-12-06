import { useEffect, useMemo, useRef, useState } from 'react'
import { toast } from 'sonner'

import { confirmDialog } from '@/components/common/ConfirmDialog'
import { Dialog } from '@/components/common/Dialog'
import { Tag } from '@/components/common/StatusTag'
import { toastApiError } from '@/lib/apiToast'
import type { AdminModelItem } from '@/types'

import {
  adminCapabilityApi,
  adminModelFieldsApi,
  type CapabilityResponse,
  type ContractIssue,
  type ModelFieldsResponse,
} from '../contract/api'
import { ExtraParamsPanel } from './ExtraParamsPanel'
import { withImagePresetDefaults } from './imagePresets'
import { ImageRulePanel } from './ImageRulePanel'
import { LlmRulePanel } from './LlmRulePanel'
import { MusicRulePanel } from './MusicRulePanel'
import { TtsRulePanel } from './TtsRulePanel'
import { VideoRulePanel } from './VideoRulePanel'
import type { CapabilityRules, ExtraParam } from './rules'

const KIND_LABEL: Record<string, string> = {
  llm: '语言模型',
  image: '图片模型',
  video: '视频模型',
  tts: '语音模型',
  music: '音乐模型',
}

export function CapabilityDialog({
  open,
  model,
  onClose,
  onSaved,
}: {
  open: boolean
  model: AdminModelItem | null
  onClose: () => void
  onSaved?: () => void
}) {
  const [data, setData] = useState<CapabilityResponse | null>(null)
  const [fields, setFields] = useState<ModelFieldsResponse | null>(null)
  const [rules, setRules] = useState<CapabilityRules>({ kind: '' })
  const [extra, setExtra] = useState<ExtraParam[]>([])
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)
  const [dirty, setDirty] = useState(false)
  const [error, setError] = useState('')
  const requestId = useRef(0)

  useEffect(() => {
    if (!open || !model) return
    const id = ++requestId.current
    setLoading(true)
    setError('')
    setDirty(false)
    setData(null)
    void (async () => {
      try {
        const [capability, catalog] = await Promise.all([
          adminCapabilityApi.get(model.id),
          adminModelFieldsApi.get(),
        ])
        if (id !== requestId.current) return
        setData(capability)
        setFields(catalog)
        const initial = capability.rules ?? { kind: '' }
        // 新建图片模型（未保存过）直接带出桌面端的内置画幅、档位和像素矩阵。
        setRules(!capability.configured && initial.kind === 'image' ? withImagePresetDefaults(initial) : initial)
        setExtra(capability.extra_params ?? [])
      } catch (e) {
        if (id !== requestId.current) return
        setError(e instanceof Error ? e.message : String(e))
      } finally {
        if (id === requestId.current) setLoading(false)
      }
    })()
  }, [open, model])

  const kind = rules.kind || ''
  const issues: ContractIssue[] = data?.issues ?? []
  const presets = useMemo(() => fields?.reasoningPresets ?? [], [fields])

  function updateRules(next: CapabilityRules): void {
    setRules(next)
    setDirty(true)
  }

  function updateExtra(next: ExtraParam[]): void {
    setExtra(next)
    setDirty(true)
  }

  async function restoreSuggestions(): Promise<void> {
    if (!data) return
    const ok = await confirmDialog({
      title: '恢复建议值',
      body: '将用后端建议值覆盖当前规则，额外参数保持不变。',
      okText: '恢复',
    })
    if (!ok) return
    const suggested = data.suggestions ?? { kind }
    setRules(suggested.kind === 'image' ? withImagePresetDefaults(suggested) : suggested)
    setDirty(true)
    toast('已恢复为建议值（尚未保存）')
  }

  async function requestClose(): Promise<void> {
    if (saving) return
    if (!dirty) {
      onClose()
      return
    }
    const ok = await confirmDialog({
      title: '放弃未保存的修改？',
      body: '能力配置还没有保存，关闭后本次修改会丢失。',
      okText: '放弃修改',
      okVariant: 'danger',
    })
    if (!ok) return
    setDirty(false)
    onClose()
  }

  async function save(): Promise<void> {
    if (!model || saving) return
    setSaving(true)
    setError('')
    try {
      const saved = await adminCapabilityApi.save(model.id, rules, extra, data?.version)
      setDirty(false)
      if (saved.issues?.length) {
        toast.warning(`已保存，但还有 ${saved.issues.length} 条规则问题`, {
          description: saved.issues
            .slice(0, 3)
            .map((issue) => issue.message)
            .join('；'),
        })
      } else {
        toast.success('能力配置已保存')
      }
      onSaved?.()
      onClose()
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e)
      setError(msg)
      toastApiError(e, msg)
    } finally {
      setSaving(false)
    }
  }

  const title = `模型能力 · ${model?.display_name ?? model?.id ?? ''}`
  const kindTone =
    kind === 'image'
      ? 'purple'
      : kind === 'video'
        ? 'danger'
        : kind === 'tts'
          ? 'warning'
          : kind === 'music'
            ? 'success'
            : 'primary'

  const statusTag = (() => {
    if (loading || !data) return null
    if (dirty) return <Tag tone="info">已修改</Tag>
    if (!data.configured) return <Tag tone="warning">建议值</Tag>
    return <Tag tone="success">已保存 v{data.version}</Tag>
  })()

  return (
    <Dialog
      open={open}
      onClose={() => void requestClose()}
      title={title}
      size="xl"
      headExtra={
        <div className="row-acts">
          {kind ? <Tag tone={kindTone}>{KIND_LABEL[kind] ?? kind}</Tag> : null}
          {statusTag}
          {issues.length ? <Tag tone="danger">{issues.length} 项问题</Tag> : null}
        </div>
      }
      footerStart={
        data?.configured ? (
          <button
            type="button"
            className="btn"
            disabled={loading || saving || !data}
            onClick={() => void restoreSuggestions()}
          >
            恢复建议值
          </button>
        ) : undefined
      }
      actions={[
        { label: '取消', onClick: () => void requestClose() },
        {
          label: saving ? '保存中…' : '保存能力',
          variant: 'primary',
          disabled: loading || saving || !data,
          onClick: () => void save(),
        },
      ]}
    >
      {loading ? (
        <div className="cap-empty">正在读取能力规则…</div>
      ) : !data ? (
        <div className="cap-issues">{error || '无法读取该模型的能力配置。'}</div>
      ) : (
        <>
          {error ? (
            <div className="cap-issues" role="alert">
              {error}
            </div>
          ) : null}
          {issues.length ? (
            <div className="cap-issues" role="status">
              <b>{issues.length} 项规则问题</b>
              <ul>
                {issues.map((issue, index) => (
                  <li key={`${issue.path}-${index}`}>
                    <code>{issue.path || issue.code}</code> {issue.message}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          {kind === 'image' ? (
            <ImageRulePanel
              key={model?.id}
              rules={rules}
              onChange={updateRules}
              disabled={saving}
              configured={data?.configured === true}
            />
          ) : kind === 'video' ? (
            <VideoRulePanel key={model?.id} rules={rules} onChange={updateRules} disabled={saving} />
          ) : kind === 'llm' ? (
            <LlmRulePanel
              key={model?.id}
              rules={rules}
              presets={presets}
              onChange={updateRules}
              disabled={saving}
            />
          ) : kind === 'tts' ? (
            <TtsRulePanel key={model?.id} rules={rules} onChange={updateRules} disabled={saving} />
          ) : kind === 'music' ? (
            <MusicRulePanel key={model?.id} rules={rules} onChange={updateRules} disabled={saving} />
          ) : (
            <div className="cap-issues">该模型的模态不支持能力配置。</div>
          )}

          <ExtraParamsPanel params={extra} onChange={updateExtra} disabled={saving} />
        </>
      )}
    </Dialog>
  )
}
