import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { EndpointEditor, recommendedEndpointsOf } from "@/pages/admin/model-service/EndpointEditor";
import type { SchemaCapability, SchemaEndpoint } from "@/lib/api/schema";

/**
 * 端点编辑器 v4 单一结构回归（v4 方案 §4 场景表）。
 *
 * 注意：本文件是**测试夹具**，含端点 key 字面量与 desc 文案，豁免 A2
 * （「web/src 零端点常量」检查排除测试夹具）。
 *
 * 守点：
 *   - 当前模态组**直接平铺**（D1）：无摘要行、无包裹主内容的 details；
 *     单端点模态自然只有 1 行（S14 由 catalog 驱动，无前端特判）；
 *   - 跨模态增量添加器（D2/S13）：已选 chips 明面（× 移除）+ 默认收起的
 *     分组 details，组内只列未勾选的端点；
 *   - 目录级能力引用不显示（D3）：仅保留自洽缺口 warning（S7）；
 *   - stale 脏值可见（S9）；「恢复推荐」重置为策划集（A1/S10）。
 */

// 夹具：key 字面量仅存在于测试（豁免 A2）。
function ep(over: Partial<SchemaEndpoint> & { key: string; modality: string }): SchemaEndpoint {
  return {
    kind: over.key,
    method: "POST",
    path: `/v1/${over.key}`,
    async: false,
    bridge_allowed: false,
    binary: false,
    spec_supported: true,
    ...over,
  };
}

const CATALOG: SchemaEndpoint[] = [
  ep({ key: "chat/completions", modality: "chat", recommended: true, desc: "对话补全，主流聊天接口" }),
  ep({ key: "completions", modality: "chat", desc: "文本补全，旧版单轮接口" }),
  ep({ key: "responses", modality: "chat", recommended: true, desc: "Responses 接口，新版对话与工具调用" }),
  ep({ key: "images/generations", modality: "image", recommended: true, desc: "文生图" }),
  ep({ key: "images/edits", modality: "image", desc: "改图 / 图生图，需要上传原图" }),
  ep({ key: "video/generations", modality: "video", recommended: true, desc: "视频生成，提交后轮询取结果" }),
  ep({ key: "embeddings", modality: "embedding", recommended: true, desc: "把文本变成向量，用于检索与聚类" }),
];

const CAPS: SchemaCapability[] = [
  { key: "image_edit", label: "图生图", modalities: ["image"], endpoint: "images/edits" },
];

afterEach(cleanup);

describe("EndpointEditor 当前模态组（直接平铺，v4 D1）", () => {
  it("单端点模态：组头 + 1 行平铺，无摘要行、无包裹 details", () => {
    render(<EndpointEditor catalog={CATALOG} capabilities={[]} modality="video" value={["video/generations"]} onChange={() => {}} />);
    expect(screen.getByTestId("ep-video/generations")).toBeTruthy();
    expect(screen.getByText(/视频端点 · 1 项/)).toBeTruthy();
    // v3 的摘要行判废：无「N 个端点」计数、无未声明警示态
    expect(screen.queryByText(/个端点/)).toBeNull();
    expect(screen.queryByText(/未声明 · 运行按模态兜底/)).toBeNull();
    // 主内容不被 details 包裹：checkbox 直接可见
    expect((screen.getByTestId("ep-video/generations") as HTMLInputElement).checked).toBe(true);
    // 跨模态添加器仍存在（S13）
    expect(screen.getByText(/跨模态端点 · 按模态添加/)).toBeTruthy();
  });

  it("未勾选时给 muted 兜底说明（S3）；恢复推荐重置为策划集（S10）", () => {
    const onChange = vi.fn();
    const { rerender } = render(
      <EndpointEditor catalog={CATALOG} capabilities={[]} modality="video" value={["video/generations"]} onChange={onChange} />,
    );
    fireEvent.click(screen.getByTestId("ep-video/generations"));
    expect(onChange).toHaveBeenCalledWith([]);
    rerender(<EndpointEditor catalog={CATALOG} capabilities={[]} modality="video" value={[]} onChange={onChange} />);
    expect(screen.getByText(/未勾选 = 运行按模态兜底/)).toBeTruthy();
    fireEvent.click(screen.getByTestId("ep-restore"));
    expect(onChange).toHaveBeenCalledWith(["video/generations"]);
  });

  it("多端点模态：平铺行 + 推荐小标只标当前模态（S4）", () => {
    render(<EndpointEditor catalog={CATALOG} capabilities={[]} modality="chat" value={["completions"]} onChange={() => {}} />);
    // chat 组 3 行全部直接可见；「推荐」恰 2 个（跨模态区不标）
    expect(screen.getByTestId("ep-chat/completions")).toBeTruthy();
    expect(screen.getByTestId("ep-completions")).toBeTruthy();
    expect(screen.getByTestId("ep-responses")).toBeTruthy();
    expect(screen.getAllByText("推荐").length).toBe(2);
  });

  it("恢复推荐重置为 catalog 策划集（A1）", () => {
    const onChange = vi.fn();
    render(<EndpointEditor catalog={CATALOG} capabilities={[]} modality="chat" value={[]} onChange={onChange} />);
    fireEvent.click(screen.getByTestId("ep-restore"));
    expect(onChange).toHaveBeenCalledWith(["chat/completions", "responses"]);
  });
});

describe("EndpointEditor 跨模态增量添加器（v4 D2/S13）", () => {
  it("已选跨模态端点 = 明面 chips，× 移除；添加器默认收起", () => {
    const onChange = vi.fn();
    render(
      <EndpointEditor
        catalog={CATALOG}
        capabilities={[]}
        modality="chat"
        value={["chat/completions", "images/generations"]}
        onChange={onChange}
      />,
    );
    const chips = document.querySelectorAll(".ms-ep-chip");
    expect(chips.length).toBe(1);
    expect(chips[0].textContent).toContain("images/generations");
    fireEvent.click(screen.getByTestId("ep-remove-images/generations"));
    expect(onChange).toHaveBeenCalledWith(["chat/completions"]);
    // 添加器默认收起（闭合 details 的内容在 DOM 里但不可见）
    const fold = document.querySelector("details.ms-ep-fold") as HTMLDetailsElement;
    expect(fold.hasAttribute("open")).toBe(false);
  });

  it("展开添加器：按模态分组、只列未勾选端点；点选即加入", () => {
    const onChange = vi.fn();
    render(
      <EndpointEditor
        catalog={CATALOG}
        capabilities={[]}
        modality="chat"
        value={["images/generations"]}
        onChange={onChange}
      />,
    );
    fireEvent.click(screen.getByText(/跨模态端点 · 按模态添加/));
    // images/generations 已选，不重复出现在分组里；图像组只剩 edits
    expect(screen.queryByTestId("ep-images/generations")).toBeNull();
    expect(screen.getByTestId("ep-images/edits")).toBeTruthy();
    expect(screen.getByText("图像")).toBeTruthy();
    expect(screen.getByText("视频")).toBeTruthy();
    fireEvent.click(screen.getByTestId("ep-images/edits"));
    expect(onChange).toHaveBeenCalledWith(["images/generations", "images/edits"]);
  });
});

describe("EndpointEditor 自洽警示与 stale（S7/S9）", () => {
  it("声明了能力但未勾其端点 → 行下 warning，不阻断；目录级引用不显示（D3）", () => {
    render(
      <EndpointEditor
        catalog={CATALOG}
        capabilities={CAPS}
        modality="image"
        value={["images/generations"]}
        declaredCapabilities={["image_edit"]}
        onChange={() => {}}
      />,
    );
    expect(screen.getByText(/已声明能力 图生图 但未勾选其端点/)).toBeTruthy();
    // 目录级引用噪音判废：能力未声明时不出任何「← 能力」行
    expect(document.querySelectorAll(".ms-ep-ref--warn, [class*='← 能力']").length).toBe(0);
  });

  it("stale 脏值芯片与「清理」可见（S9）；清理回调剔除闭集外的键", () => {
    const onChange = vi.fn();
    render(
      <EndpointEditor
        catalog={CATALOG}
        capabilities={[]}
        modality="chat"
        value={["chat/completions", "legacy/endpoint"]}
        onChange={onChange}
      />,
    );
    expect(document.querySelector(".ms-ep-stale .badge-warning")?.textContent).toBe("legacy/endpoint");
    fireEvent.click(screen.getByText("清理"));
    expect(onChange).toHaveBeenCalledWith(["chat/completions"]);
  });
});

describe("recommendedEndpointsOf", () => {
  it("只取当前模态的 recommended 键，保持 catalog 顺序", () => {
    expect(recommendedEndpointsOf(CATALOG, "chat")).toEqual(["chat/completions", "responses"]);
    expect(recommendedEndpointsOf(CATALOG, "image")).toEqual(["images/generations"]);
    expect(recommendedEndpointsOf(CATALOG, "music")).toEqual([]);
  });
});
