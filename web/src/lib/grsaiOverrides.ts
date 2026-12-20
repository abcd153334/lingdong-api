/**
 * Grsai 渠道 `model_overrides` 的最小表单辅助（纯函数，可单测）。
 *
 * 权威校验在 `backend/internal/relay/adapters/grsaiapi.go` 的 `parseGrsaiOptions`
 * （DisallowUnknownFields + 体积上限 + 已知模型协议锁）。这里只做“运营一改就会踩”的
 * JSON 形状与协议枚举校验；`auth_prefix` / `paths` / `resolution_map` 不在此编辑，
 * 保存时原样保留既有 `adapter_options` 中的这些键。
 */
import { GRSAI_PROTOCOLS } from "./adapterOptions.gen";

const GRSAI_PROTOCOL_SET = new Set<string>(GRSAI_PROTOCOLS);
const ALLOWED_OVERRIDE_KEYS = new Set(["protocol", "upstream_model"]);

export interface GrsaiOverridesParseResult {
  value?: Record<string, Record<string, string>>;
  error?: string;
}

/** 把既有 `adapter_options.model_overrides` 渲染成文本域内容（空 = 未配置）。 */
export function stringifyGrsaiOverrides(raw: unknown): string {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return "";
  if (Object.keys(raw as Record<string, unknown>).length === 0) return "";
  try {
    return JSON.stringify(raw, null, 2);
  } catch {
    return "";
  }
}

/**
 * 解析并校验 `model_overrides` 文本。
 *
 * 允许的子键与后端 `grsaiOverride` 一致：`protocol` 与历史兼容的 `upstream_model`
 * （后者后端接受但已废弃，保留以便老配置可保存不丢）。未知子键必须拒绝——
 * 后端严格解码会因为一个多出来的键拒绝整条渠道。
 */
export function parseGrsaiOverrides(text: string): GrsaiOverridesParseResult {
  const trimmed = text.trim();
  if (!trimmed) return { value: {} };
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    return { error: "model_overrides 不是合法 JSON" };
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    return { error: "model_overrides 必须是 JSON 对象（键为平台模型 ID）" };
  }
  const out: Record<string, Record<string, string>> = {};
  for (const [modelId, raw] of Object.entries(parsed as Record<string, unknown>)) {
    const id = modelId.trim();
    if (!id) return { error: "model_overrides 的模型 ID 不能为空" };
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
      return { error: `model_overrides.${id} 必须是对象` };
    }
    const entry: Record<string, string> = {};
    for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
      if (!ALLOWED_OVERRIDE_KEYS.has(k)) {
        return { error: `model_overrides.${id} 含未知字段 ${k}（允许 protocol / upstream_model）` };
      }
      if (typeof v !== "string") {
        return { error: `model_overrides.${id}.${k} 必须是字符串` };
      }
      const val = v.trim();
      if (k === "protocol" && val && !GRSAI_PROTOCOL_SET.has(val)) {
        return {
          error: `model_overrides.${id}.protocol 不支持 ${val}（可选：${GRSAI_PROTOCOLS.join(" / ")}）`,
        };
      }
      if (val) entry[k] = val;
    }
    out[id] = entry;
  }
  return { value: out };
}

/**
 * 只替换既有 `adapter_options` 里的 `model_overrides`，其余键（auth_prefix/paths/
 * resolution_map/未知键）原样保留。
 *
 * 返回值语义：
 *   - null：新建渠道且未配置任何 override → 调用方不下发 adapter_options；
 *   - {}：原有配置只有被清空的 model_overrides → 显式下发空对象（后端按默认解析）；
 *   - 其它：合并后的对象。
 */
export function mergeGrsaiAdapterOptions(
  existing: Record<string, unknown> | null | undefined,
  overrides: Record<string, Record<string, string>>,
): Record<string, unknown> | null {
  const hasExisting = !!existing && typeof existing === "object" && !Array.isArray(existing);
  const base: Record<string, unknown> = hasExisting ? { ...existing } : {};
  if (Object.keys(overrides).length > 0) base.model_overrides = overrides;
  else delete base.model_overrides;
  if (Object.keys(base).length > 0) return base;
  return hasExisting ? {} : null;
}
