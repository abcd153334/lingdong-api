import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { AdsTab } from "@/pages/admin/apps/tabs/AdsTab";
import type { AdminAppAd, AdminAppItem } from "@/types";

const state = vi.hoisted(() => ({
  params: [] as unknown[],
  status: vi.fn(async () => undefined),
  remove: vi.fn(async () => undefined),
  restore: vi.fn(async () => undefined),
  confirm: vi.fn(async (..._args: unknown[]) => true),
  items: [] as AdminAppAd[],
  trashItems: [] as AdminAppAd[],
}));

vi.mock("@/lib/api", () => ({
  useAdminAppAdsQuery: (_id: number, params: unknown) => {
    state.params.push(params);
    return {
      data: { items: state.items, total: state.items.length },
      isPending: false,
      isError: false,
    };
  },
  useAdminAppAdTrashQuery: () => ({
    data: { items: state.trashItems, total: state.trashItems.length },
    isPending: false,
    isError: false,
  }),
  useSetAppAdStatusMutation: () => ({ mutateAsync: state.status, isPending: false }),
  useDeleteAppAdMutation: () => ({ mutateAsync: state.remove, isPending: false }),
  useRestoreAppAdMutation: () => ({ mutateAsync: state.restore, isPending: false }),
}));

vi.mock("@/components/common/ConfirmDialog", () => ({
  confirmDialog: (...args: unknown[]) => state.confirm(...args),
}));
vi.mock("@/components/common/Toaster", () => ({ toastOk: vi.fn() }));
vi.mock("@/lib/apiToast", () => ({ toastApiError: vi.fn() }));
vi.mock("@/pages/admin/apps/tabs/AdEditorDrawer", () => ({
  AdEditorDrawer: ({ open }: { open: boolean }) => (open ? <div data-testid="ad-drawer">drawer</div> : null),
}));

const APP: AdminAppItem = {
  id: 7,
  slug: "default",
  name: "默认应用",
  description: "",
  status: 1,
  allow_self_issue: true,
  access_mode: "self_service",
  display_name: "灵动视频",
  tagline: "",
  logo_url: "",
  maintenance_mode: false,
  maintenance_message: "",
  created_at: "",
  key_count: 0,
  active_key_count: 0,
  user_count: 0,
  used: 0,
  paid_cent: 0,
  paid_count: 0,
  calls_7d: 0,
  notice_count: 0,
  latest_release: null,
  has_module: true,
  module_name: "默认应用",
};

const AD: AdminAppAd = {
  id: 3,
  slot: "home_top_banner",
  title: "顶部活动",
  image_icon: "upload:1",
  image_url: "/api/icons/u/1",
  image_width: 1920,
  image_height: 240,
  link_type: "external",
  link_url: "https://example.com/a",
  open_mode: "new",
  platforms: "all",
  sort_order: 1,
  enabled: true,
  created_at: "",
};

beforeEach(() => {
  state.params = [];
  state.status.mockClear();
  state.remove.mockClear();
  state.restore.mockClear();
  state.confirm.mockClear();
  state.items = [AD];
  state.trashItems = [];
});

describe("AdsTab", () => {
  it("渲染广告行并在切换广告位筛选时重置页码并传入 slot", async () => {
    const user = userEvent.setup();
    render(<AdsTab app={APP} />);
    expect(screen.getByText("顶部活动")).toBeTruthy();
    expect(screen.getAllByText("顶部通栏").length).toBeGreaterThan(0);
    expect(screen.getByText("全部平台")).toBeTruthy();
    expect(screen.getByText(/外链 · https:\/\/example.com\/a · 新窗口/)).toBeTruthy();

    await user.selectOptions(screen.getByLabelText("按广告位筛选"), "home_create_cards");
    expect(state.params[state.params.length - 1]).toMatchObject({ page: 1, slot: "home_create_cards" });
  });

  it("停用开关与删除确认调用对应 mutation；点击新建打开抽屉", async () => {
    const user = userEvent.setup();
    render(<AdsTab app={APP} />);

    await user.click(screen.getByLabelText("启用广告：顶部活动"));
    expect(state.status).toHaveBeenCalledWith({ id: 7, aid: 3, enabled: false });

    await user.click(screen.getByRole("button", { name: "删除" }));
    expect(state.confirm).toHaveBeenCalled();
    expect(state.remove).toHaveBeenCalledWith({ id: 7, aid: 3 });

    await user.click(screen.getByRole("button", { name: "新建广告" }));
    expect(screen.getByTestId("ad-drawer")).toBeTruthy();
  });

  it("空列表显示引导文案", () => {
    state.items = [];
    render(<AdsTab app={APP} />);
    expect(screen.getByText("还没有广告")).toBeTruthy();
  });

  it("回收站展示软删广告并支持恢复", async () => {
    const user = userEvent.setup();
    state.trashItems = [
      { ...AD, id: 9, title: "已删广告", deleted_at: "2026-12-26T00:54:03Z" },
    ];
    render(<AdsTab app={APP} />);

    await user.click(screen.getByRole("button", { name: "回收站" }));
    expect(screen.getByText("已删广告")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "恢复" }));
    expect(state.restore).toHaveBeenCalledWith({ id: 7, aid: 9 });
  });
});
