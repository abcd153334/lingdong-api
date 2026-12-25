import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { AppManageDialog } from "@/pages/admin/apps/AppManageDialog";
import type { AdminAppItem } from "@/types";

vi.mock("@/lib/api", () => ({
  useSetAppStatusMutation: () => ({ mutate: vi.fn(), isPending: false }),
  useUpdateAppMutation: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@/pages/admin/apps/AppEditDialog", () => ({
  AppEditDialog: () => null,
}));

vi.mock("@/pages/admin/apps/tabs/OverviewTab", () => ({
  OverviewTab: () => <div data-testid="panel-overview">概览内容</div>,
}));
vi.mock("@/pages/admin/apps/tabs/BrandTab", () => ({
  BrandTab: () => <div data-testid="panel-brand">品牌内容</div>,
}));
vi.mock("@/pages/admin/apps/tabs/NoticesTab", () => ({
  NoticesTab: () => <div data-testid="panel-notices">公告内容</div>,
}));
vi.mock("@/pages/admin/apps/tabs/AdsTab", () => ({
  AdsTab: () => <div data-testid="panel-ads">广告内容</div>,
}));
vi.mock("@/pages/admin/apps/tabs/ReleasesTab", () => ({
  ReleasesTab: () => <div data-testid="panel-releases">版本内容</div>,
}));

vi.mock("@/apps/registry.gen", () => ({
  appModuleOf: (slug: string) =>
    slug === "default"
      ? {
          slug: "default",
          name: "默认应用",
          tabs: [
            {
              key: "operations",
              label: "运营",
              order: 30,
              icon: "sliders",
              Component: () => <div data-testid="panel-operations">运营内容</div>,
            },
          ],
        }
      : null,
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

describe("AppManageDialog 左分区导航", () => {
  it("左栏包含核心分区与应用包页签，不含官网；默认打开概览", () => {
    render(<AppManageDialog app={APP} onClose={() => {}} onOpenKeys={() => {}} />);

    expect(screen.getByRole("dialog", { name: "灵动视频 · 应用管理" })).toBeTruthy();
    const rail = document.querySelector(".app-manage-rail") as HTMLElement;
    expect(rail).toBeTruthy();
    expect(document.querySelector(".app-manage-pane")).toBeTruthy();

    for (const name of ["概览", "品牌", "公告", "广告", "版本", "运营"]) {
      expect(screen.getByRole("button", { name })).toBeTruthy();
    }
    expect(screen.queryByRole("button", { name: "官网" })).toBeNull();
    expect(screen.getByTestId("panel-overview")).toBeTruthy();
  });

  it("切到应用包页签渲染模块内容，其它面板保活", async () => {
    const user = userEvent.setup();
    render(<AppManageDialog app={APP} onClose={() => {}} onOpenKeys={() => {}} />);

    await user.click(screen.getByRole("button", { name: "运营" }));
    expect(screen.getByTestId("panel-operations")).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "品牌" }));
    expect(screen.getByTestId("panel-brand")).toBeTruthy();
    // 已访问过的面板仍在 DOM 中（keepMounted）
    expect(screen.getByTestId("panel-operations")).toBeTruthy();
  });
});
