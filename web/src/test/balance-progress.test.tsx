import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";

import { BalanceProgress } from "@/components/portal/BalanceProgress";
import { resetMoneyCtx, setMoneyCtx } from "@/lib/money";
import type { GroupProgress } from "@/types";

const DATA: GroupProgress = {
  enabled: true,
  total_paid: 120_000_000,
  next_group: "svip",
  remaining: 380_000_000,
  top_threshold: 1_000_000_000,
  percent: 12,
  levels: [
    { group: "default", threshold: 0, discount: 1_000_000, reached: true, current: false },
    { group: "vip", threshold: 100_000_000, discount: 900_000, reached: true, current: true },
    { group: "svip", threshold: 500_000_000, discount: 800_000, reached: false, current: false },
    { group: "ssvip", threshold: 1_000_000_000, discount: 700_000, reached: false, current: false },
  ],
};

beforeEach(() => {
  resetMoneyCtx();
  setMoneyCtx({ currency: "CNY", scale: 1_000_000, otherCurrency: "USD", cnyPerUsd: 7.2 });
});

describe("BalanceProgress", () => {
  it("累计充值对齐下一档门槛，并展示每组折扣与等级徽标", () => {
    const { container } = render(<BalanceProgress data={DATA} loading={false} />);
    expect(screen.getByText(/累计充值/)).toBeTruthy();
    // 分母是下一个要到达的档位（svip 500），不是最高档（1000）
    expect(screen.getByText("¥120.00 / ¥500.00")).toBeTruthy();
    expect(screen.getByText(/距离/)).toBeTruthy();
    expect(screen.getByText("vip")).toBeTruthy();
    expect(screen.getByText("¥100.00 · 9 折")).toBeTruthy();
    expect(screen.getByText("¥1,000.00 · 7 折")).toBeTruthy();
    // default 是兜底档，不进入里程碑
    expect(screen.queryByText("default")).toBeNull();
    // 每个里程碑名称前都有一枚按档位着色的徽标（3 个非 default 档）
    expect(container.querySelectorAll(".bp-name svg")).toHaveLength(3);
    // 冗余文案必须不存在
    expect(screen.queryByText(/仅统计已支付/)).toBeNull();
    expect(screen.queryByText(/自动升级中/)).toBeNull();
    expect(screen.queryByText(/数据更新于/)).toBeNull();
  });

  it("加载中只渲染骨架，不出现业务文案", () => {
    const { container } = render(<BalanceProgress loading />);
    expect(container.querySelector(".bp-skeleton")).toBeTruthy();
    expect(screen.queryByText(/累计充值/)).toBeNull();
  });

  it("功能关闭时不渲染任何内容", () => {
    const { container } = render(<BalanceProgress data={{ ...DATA, enabled: false }} loading={false} />);
    expect(container.firstChild).toBeNull();
  });
});
