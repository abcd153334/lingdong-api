import { apiClient } from '@/lib/apiClient'

import type { CapabilityRules, ExtraParam } from '../capability/rules'

export type { CapabilityRules, ExtraParam } from '../capability/rules'

export interface ContractIssue {
  path: string
  code: string
  message: string
}

export interface CapabilityResponse {
  model: string
  version: number
  configured: boolean
  rules: CapabilityRules
  suggestions: CapabilityRules
  extra_params: ExtraParam[]
  issues: ContractIssue[]
  derived: unknown
  contract: unknown
  contract_version: number
}

export interface CapabilitySaveResponse {
  model: string
  version: number
  contract_hash: string
  issues: ContractIssue[]
}

export interface ModelFieldOption {
  value: string
  label: string
}

export interface ModelFieldMeta {
  label: string
  control: string
  group: string
  help?: string
  options?: ModelFieldOption[]
  dependsOn?: string
  placeholder?: string
  numeric?: boolean
  min?: number
  max?: number
  zeroAsEmpty?: boolean
  advanced?: boolean
  stack?: boolean
}

export interface ReasoningPreset {
  id: string
  label: string
  group: string
  description: string
  tip?: string
  levels?: string[]
  fields?: Record<string, Record<string, unknown>>
  off?: Record<string, unknown> | null
  target?: 'top' | 'extraBody'
  defaultLevel?: string
  defaultEnabled?: boolean
  toggleOnly?: boolean
}

export interface ModelFieldsResponse {
  version: number
  languages?: Array<{ value: string; label: string }>
  capabilities?: {
    groups: Array<{ id: string; label: string; icon?: string; order: number }>
    modalities: Record<string, string[]>
    fields: Record<string, ModelFieldMeta>
  }
  templates?: Record<string, unknown>
  reasoningPresets?: ReasoningPreset[]
}

export const adminCapabilityApi = {
  get(modelId: string) {
    return apiClient.get<CapabilityResponse>(
      `/admin/model-capabilities/${encodeURIComponent(modelId)}`,
    )
  },
  save(
    modelId: string,
    rules: CapabilityRules,
    extraParams: ExtraParam[],
    baseVersion?: number,
  ) {
    return apiClient.put<CapabilitySaveResponse>(
      `/admin/model-capabilities/${encodeURIComponent(modelId)}`,
      {
        rules,
        extra_params: extraParams,
        ...(baseVersion !== undefined ? { base_version: baseVersion } : {}),
      },
    )
  },
}

export const adminModelFieldsApi = {
  get() {
    return apiClient.get<ModelFieldsResponse>('/admin/model-fields')
  },
}
