import { describe, expect, it } from "vitest";

import type { ChannelUpstreamModel } from "@/types";

import { filterUpstreamModels, importRowStatus, isImportable } from "./modelImport";

const base: ChannelUpstreamModel = {
  id: "gpt-4o",
  name: "GPT-4o",
  owned_by: "openai",
  created_at: 0,
  suggested_model_id: "gpt-4o",
  suggested_modality: "chat",
  suggested_billing_mode: "tokens",
  suggested_adapter_id: "openai",
  suggested_adapter_label: "OpenAI 兼容",
  adapter_fallback: true,
  model_exists: false,
  model_enabled: false,
  binding_exists: false,
  binding_enabled: false,
  supported: true,
};

describe("modelImport", () => {
  it("已绑定与冲突不可导入，警告状态仍可导入", () => {
    expect(isImportable({ ...base, binding_exists: true }, "gpt-4o", false)).toBe(false);
    expect(isImportable(base, "gpt-4o", true)).toBe(false);
    expect(importRowStatus({ ...base, supported: false }, "gpt-4o", false)).toBe("warning");
    expect(isImportable({ ...base, supported: false }, "gpt-4o", false)).toBe(true);
  });

  it("搜索匹配 id/name/owned_by", () => {
    expect(filterUpstreamModels([base], "gpt")).toHaveLength(1);
    expect(filterUpstreamModels([base], "openai")).toHaveLength(1);
    expect(filterUpstreamModels([base], "nope")).toHaveLength(0);
  });
});
