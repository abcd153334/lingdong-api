import { render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { ChannelItem } from "@/types";

import { Rail } from "@/pages/admin/model-service/Rail";
import type { RailModel } from "@/pages/admin/model-service/grouping";

const ch = (id: number, name: string, adapterId: string, patch: Partial<ChannelItem> = {}): ChannelItem =>
  ({
    id,
    name,
    adapter_id: adapterId,
    status: 1,
    base_url: "https://example.com",
    key_count: 1,
    key_enabled_count: 1,
    weight: 1,
    priority: 1,
    bound_models: [],
    ...patch,
  }) as unknown as ChannelItem;

const model: RailModel = {
  groups: [
    {
      id: "spec:my-gw",
      label: "我的网关",
      builtin: false,
      editable: true,
      iconUrl: "",
      disabled: false,
      channels: [ch(11, "主线路", "spec:my-gw"), ch(12, "备用线路", "spec:my-gw")],
    },
    {
      id: "openai",
      label: "OpenAI",
      builtin: true,
      editable: false,
      iconUrl: "",
      disabled: false,
      channels: [ch(13, "官方", "openai")],
    },
  ],
  orphans: [ch(14, "失联线路", "spec:gone", { status: 3 })],
};

function renderRail(props: Partial<Parameters<typeof Rail>[0]> = {}) {
  const onToggleAdapter = vi.fn();
  const onToggleOrphans = vi.fn();
  const onManageAdapter = vi.fn();
  const utils = render(
    <Rail
      model={model}
      open=""
      activeChannel={null}
      loading={false}
      error={null}
      onRetry={vi.fn()}
      drawer={false}
      drawerOpen={false}
      onCloseDrawer={vi.fn()}
      onToggleAdapter={onToggleAdapter}
      onToggleOrphans={onToggleOrphans}
      onShowAll={vi.fn()}
      onSelectChannel={vi.fn()}
      onCreateChannel={vi.fn()}
      onCreateAdapter={vi.fn()}
      onManageAdapter={onManageAdapter}
      onDrillBack={vi.fn()}
      {...props}
    />,
  );
  return { ...utils, onToggleAdapter, onToggleOrphans, onManageAdapter };
}

describe("左栏：只有适配器", () => {
  it("任何时刻都不把渠道名写进左栏（渠道属于浮层）", () => {
    const { container } = renderRail();
    const rail = container.querySelector(".ms-rail") as HTMLElement;
    expect(rail.textContent).not.toContain("主线路");
    expect(rail.textContent).not.toContain("失联线路");
  });

  it("「全部模型」在列表之前，且在 loading / error 时仍然可点", () => {
    const { container, rerender } = renderRail({ loading: true });
    const rail = container.querySelector(".ms-rail") as HTMLElement;
    const all = within(rail).getByRole("button", { name: "全部模型" });
    const list = rail.querySelector(".ms-rail__list") as HTMLElement;
    expect(all.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    rerender(
      <Rail
        model={model}
        open=""
        activeChannel={null}
        loading={false}
        error={new Error("boom")}
        onRetry={vi.fn()}
        drawer={false}
        drawerOpen={false}
        onCloseDrawer={vi.fn()}
        onToggleAdapter={vi.fn()}
        onToggleOrphans={vi.fn()}
          onShowAll={vi.fn()}
        onSelectChannel={vi.fn()}
        onCreateChannel={vi.fn()}
        onCreateAdapter={vi.fn()}
        onManageAdapter={vi.fn()}
        onDrillBack={vi.fn()}
      />,
    );
    expect(screen.getByRole("button", { name: "全部模型" })).toBeTruthy();
    expect(screen.getByText("加载失败")).toBeTruthy();
  });

  it("卡片可访问名 = 名称 + 条数，计数本身不进可访问名", () => {
    renderRail();
    // 若把「2 条渠道」留在 a11y 树里，名字会变成「我的网关 2 条渠道 · 内置」
    expect(screen.getByRole("button", { name: "我的网关，2 条渠道" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "OpenAI，1 条渠道" })).toBeTruthy();
  });

  it("data-open 与 aria-current 分别跟随：两张卡可以同时有不同标记", () => {
    const { container } = renderRail({
      open: "spec:my-gw",
      activeChannel: ch(13, "官方", "openai"),
    });
    const openCard = container.querySelector('[data-adapter="spec:my-gw"]') as HTMLElement;
    const inViewCard = container.querySelector('[data-adapter="openai"]') as HTMLElement;
    expect(openCard.hasAttribute("data-open")).toBe(true);
    expect(openCard.getAttribute("aria-current")).toBeNull();
    expect(inViewCard.hasAttribute("data-open")).toBe(false);
    expect(inViewCard.getAttribute("aria-current")).toBe("true");
  });

  it("孤儿卡在适配器卡片之后，且不参与 aria-current", () => {
    const { container } = renderRail({ activeChannel: ch(14, "失联线路", "spec:gone") });
    const cards = [...container.querySelectorAll(".ms-rail__cards .ms-adp")];
    expect(cards).toHaveLength(3);
    expect(cards[2].getAttribute("data-orphan")).toBe("1");
    expect(cards[2].getAttribute("aria-current")).toBeNull();
  });

  it("点卡片把卡片节点一起交出去（浮层要用它做纵向锚点）", () => {
    const { container, onToggleAdapter } = renderRail();
    const card = container.querySelector('[data-adapter="openai"]') as HTMLElement;
    card.click();
    expect(onToggleAdapter).toHaveBeenCalledWith("openai", card);
  });

  it("自建适配器有管理齿轮，内置适配器没有", () => {
    const { container, onManageAdapter } = renderRail();
    const customWrap = container.querySelector('[data-adapter="spec:my-gw"]')?.parentElement as HTMLElement;
    const builtinWrap = container.querySelector('[data-adapter="openai"]')?.parentElement as HTMLElement;

    const gear = within(customWrap).getByRole("button", { name: "管理适配器：我的网关" });
    expect(within(builtinWrap).queryByRole("button", { name: /管理适配器/ })).toBeNull();

    gear.click();
    expect(onManageAdapter).toHaveBeenCalledWith("spec:my-gw");
  });

  it("抽屉形态：点卡片进钻取，底部换成「新建渠道」", () => {
    const { container } = renderRail({ drawer: true, drawerOpen: true, open: "openai" });
    const rail = container.querySelector(".ms-rail") as HTMLElement;
    expect(within(rail).getByRole("button", { name: "适配器" })).toBeTruthy();
    expect(within(rail).getByRole("button", { name: "新建渠道" })).toBeTruthy();
    // 钻取时不再渲染适配器卡片
    expect(rail.querySelector('[data-adapter="openai"]')).toBeNull();
  });
});
