import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { CapabilityStatusCell } from "@/pages/admin/model-service/CapabilityStatusCell";
import { ChannelIconsCell } from "@/pages/admin/model-service/ChannelIconsCell";
import { ModelPriceCell } from "@/pages/admin/model-service/ModelPriceCell";
import type { AdminModelItem, ChannelItem } from "@/types";

afterEach(cleanup);

function model(over: Partial<AdminModelItem> = {}): AdminModelItem {
  return {
    id: "m1",
    display_name: "模型",
    vendor: "openai",
    vendor_name: "OpenAI",
    vendor_color: "#000",
    icon_url: "",
    modality: "chat",
    billing_mode: "tokens",
    prices: {},
    spec_prices: null,
    is_free: false,
    price_ready: true,
    ...over,
  } as unknown as AdminModelItem;
}

function channel(id: number, name: string): ChannelItem {
  return { id, name, icon_url: "", status: 1 } as unknown as ChannelItem;
}

describe("ModelPriceCell · 两行价目", () => {
  it("tokens：入/出各一行，免费徽标在第二行", () => {
    render(
      <ModelPriceCell
        model={model({
          prices: { input: 1_000_000, output: 2_000_000 } as AdminModelItem["prices"],
          is_free: true,
        })}
      />,
    );
    expect(screen.getByText(/入 /)).toBeInTheDocument();
    expect(screen.getByText(/出 /)).toBeInTheDocument();
    expect(screen.getByText("免费")).toBeInTheDocument();
  });

  it("tokens：缺输出时明确显示未配置，不留空行", () => {
    render(<ModelPriceCell model={model({ prices: { input: 1_000_000 } as AdminModelItem["prices"] })} />);
    expect(screen.getByText("出 未配置")).toBeInTheDocument();
  });

  it("call：按次 + 单价", () => {
    render(
      <ModelPriceCell
        model={model({ billing_mode: "call", prices: { call: 500_000 } as AdminModelItem["prices"] })}
      />,
    );
    expect(screen.getByText("按次")).toBeInTheDocument();
    expect(screen.getByText(/\/ 次/)).toBeInTheDocument();
  });

  it("per_clip：max_n 缺省按 2 条", () => {
    render(
      <ModelPriceCell
        model={model({
          billing_mode: "spec",
          spec_prices: { kind: "per_clip", per_clip_price: 1_000_000, max_n: null } as AdminModelItem["spec_prices"],
        })}
      />,
    );
    expect(screen.getByText("按条 · 最多 2 条")).toBeInTheDocument();
    expect(screen.getByText(/\/ 条/)).toBeInTheDocument();
  });

  it("per_second：单价 + 最低消费", () => {
    render(
      <ModelPriceCell
        model={model({
          billing_mode: "spec",
          spec_prices: {
            kind: "per_second",
            per_second_price: 1_000_000,
            min_price: 200_000,
          } as AdminModelItem["spec_prices"],
        })}
      />,
    );
    expect(screen.getByText("按秒")).toBeInTheDocument();
    expect(screen.getByText(/最低/)).toBeInTheDocument();
  });

  it("待定价：两行都说清楚下一步", () => {
    render(<ModelPriceCell model={model({ price_ready: false })} />);
    expect(screen.getByText("待定价")).toBeInTheDocument();
    expect(screen.getByText("补齐价格后可启用")).toBeInTheDocument();
  });
});

describe("CapabilityStatusCell · 下游状态", () => {
  it("已进入下游：绿色已加入，齿轮打开能力配置", () => {
    const onConfigure = vi.fn();
    render(
      <CapabilityStatusCell
        model={model({ in_catalog: true, contract_version: 3 })}
        onConfigure={onConfigure}
      />,
    );
    expect(screen.getByText("已加入")).toBeInTheDocument();
    const gear = screen.getByRole("button", { name: "配置模型能力" });
    expect(gear.className).not.toContain("attention");
    fireEvent.click(gear);
    expect(onConfigure).toHaveBeenCalledTimes(1);
  });

  it("未配置：灰色未配置，齿轮提示按建议值保存", () => {
    render(
      <CapabilityStatusCell
        model={model({ in_catalog: false, contract_version: 0 })}
        onConfigure={() => {}}
      />,
    );
    expect(screen.getByText("未配置")).toBeInTheDocument();
    const gear = screen.getByRole("button", { name: "配置模型能力" });
    expect(gear.className).toContain("attention");
    expect(gear).toHaveAttribute("title", "配置模型能力（按建议值保存即可）");
  });

  it("已保存但未进入下游：琥珀色区分于未配置", () => {
    render(
      <CapabilityStatusCell
        model={model({ in_catalog: false, contract_version: 2 })}
        onConfigure={() => {}}
      />,
    );
    expect(screen.getByText("已配置·未加入")).toBeInTheDocument();
    expect(screen.queryByText("未配置")).not.toBeInTheDocument();
  });
});

describe("ChannelIconsCell · 渠道图标与虚线配置", () => {
  it("未绑定：只有虚线按钮，点击触发配置", () => {
    const onConfigure = vi.fn();
    render(
      <ChannelIconsCell
        bound={[]}
        channelById={new Map()}
        usable={0}
        total={0}
        onConfigure={onConfigure}
      />,
    );
    const btn = screen.getByRole("button", { name: "配置绑定渠道" });
    expect(btn).toHaveAttribute("title", "未绑定，点击配置渠道");
    fireEvent.click(btn);
    expect(onConfigure).toHaveBeenCalledTimes(1);
  });

  it("已绑定：可路由正常、不可路由弱化，按钮说明三态", () => {
    const onConfigure = vi.fn();
    render(
      <ChannelIconsCell
        bound={[
          { id: 1, usable: true },
          { id: 2, usable: false },
        ]}
        channelById={new Map([
          [1, channel(1, "启用渠道")],
          [2, channel(2, "停用渠道")],
        ])}
        usable={1}
        total={2}
        onConfigure={onConfigure}
      />,
    );
    expect(screen.getByTitle("启用渠道 · 可路由")).toBeInTheDocument();
    expect(screen.getByTitle("停用渠道 · 已绑定但线路未启用")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "配置绑定渠道" })).toHaveAttribute(
      "title",
      "配置绑定渠道（可路由 1 条 / 已绑定 2 条）",
    );
  });

  it("多条绑定只渲染渠道图标，不显示 +N 等文字", () => {
    render(
      <ChannelIconsCell
        bound={[
          { id: 1, usable: true },
          { id: 2, usable: true },
          { id: 3, usable: true },
        ]}
        channelById={new Map([
          [1, channel(1, "c1")],
          [2, channel(2, "c2")],
          [3, channel(3, "c3")],
        ])}
        usable={3}
        total={3}
        onConfigure={() => {}}
      />,
    );
    expect(screen.getByTitle("c1 · 可路由")).toBeInTheDocument();
    expect(screen.getByTitle("c2 · 可路由")).toBeInTheDocument();
    expect(screen.getByTitle("c3 · 可路由")).toBeInTheDocument();
    expect(screen.queryByText("+1")).not.toBeInTheDocument();
  });
});
