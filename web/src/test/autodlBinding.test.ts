import { describe, expect, it } from "vitest";
import {
  AUTODL_LEGACY_UPSTREAM,
  autodlLegacyUpstreamHint,
  autodlUpstreamError,
  autodlUpstreamLabel,
  autodlUpstreamPlaceholder,
  autodlUpstreamTip,
  isAutodlAdapter,
} from "@/lib/autodlBinding";

describe("AutoDL 绑定字段语义", () => {
  it("仅 autodl 适配器识别为 AutoDL（大小写/空白无关）", () => {
    expect(isAutodlAdapter("autodl")).toBe(true);
    expect(isAutodlAdapter(" autodl ")).toBe(true);
    expect(isAutodlAdapter("openai")).toBe(false);
    expect(isAutodlAdapter("")).toBe(false);
    expect(isAutodlAdapter(undefined)).toBe(false);
  });

  it("AutoDL 文案切换为工作流 ID，非 AutoDL 保持原文案", () => {
    expect(autodlUpstreamLabel("autodl")).toContain("工作流 ID");
    expect(autodlUpstreamLabel("openai")).toBe("上游模型名");
    expect(autodlUpstreamPlaceholder("autodl", "fallback")).toContain("minimax_h3");
    expect(autodlUpstreamPlaceholder("openai", "fallback")).toBe("fallback");
    expect(autodlUpstreamTip("autodl")).toContain("单工作流");
    expect(autodlUpstreamTip("openai", "fallback")).toBe("fallback");
  });

  it("AutoDL workflow ID 校验：空值/旧哨兵合法，非法字符集就地报错", () => {
    expect(autodlUpstreamError("autodl", "")).toBeUndefined();
    expect(autodlUpstreamError("autodl", AUTODL_LEGACY_UPSTREAM)).toBeUndefined();
    expect(autodlUpstreamError("autodl", "my_workflow-1")).toBeUndefined();
    for (const bad of ["bad id", "a/b", "工作流", "x".repeat(65)]) {
      expect(autodlUpstreamError("autodl", bad)).toContain("工作流 ID");
    }
  });

  it("非 AutoDL 永不报错（不误判）", () => {
    expect(autodlUpstreamError("openai", "bad id / 任意值")).toBeUndefined();
    expect(autodlUpstreamError(undefined, "bad id")).toBeUndefined();
  });

  it("旧哨兵值提示旧四模式保留值", () => {
    expect(autodlLegacyUpstreamHint("autodl", AUTODL_LEGACY_UPSTREAM)).toContain("旧四模式");
    expect(autodlLegacyUpstreamHint("autodl", "my_workflow")).toBeUndefined();
    expect(autodlLegacyUpstreamHint("openai", AUTODL_LEGACY_UPSTREAM)).toBeUndefined();
  });
});
