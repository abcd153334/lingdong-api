import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { AdsTab } from "@/pages/admin/apps/tabs/AdsTab";
import type { AdminAppAd, AdminAppItem } from "@/types";

const state = vi.hoisted(() => ({
  items: [] as AdminAppAd[],
  created: [] as unknown[],
  updated: [] as unknown[],
}));

vi.mock("@/lib/api", () => ({
  useAdminAppAdsQuery: () => ({
    data: { items: state.items, total: state.items.length },
    isPending: false,
    isError: false,
  }),
  useAdminAppAdTrashQuery: () => ({
    data: { items: [], total: 0 },
    isPending: false,
    isError: false,
  }),
  useSetAppAdStatusMutation: () => ({ mutateAsync: vi.fn(async () => undefined), isPending: false }),
  useDeleteAppAdMutation: () => ({ mutateAsync: vi.fn(async () => undefined), isPending: false }),
  useRestoreAppAdMutation: () => ({ mutateAsync: vi.fn(async () => undefined), isPending: false }),
  useCreateAppAdMutation: () => ({
    mutate: (vars: unknown, opts?: { onSuccess?: (v: unknown) => void }) => {
      state.created.push(vars);
      opts?.onSuccess?.({ id: 100 });
    },
    isPending: false,
  }),
  useUpdateAppAdMutation: () => ({
    mutate: (vars: unknown, opts?: { onSuccess?: (v: unknown) => void }) => {
      state.updated.push(vars);
      opts?.onSuccess?.(undefined);
    },
    isPending: false,
  }),
  useUploadAdImageMutation: () => ({
    mutateAsync: async () => ({
      id: "01j9z3k4m5n6p7q8r9s0t1v2w3",
      icon: "upload:01j9z3k4m5n6p7q8r9s0t1v2w3",
      url: "/api/icons/u/01j9z3k4m5n6p7q8r9s0t1v2w3",
      purpose: "ad_banner",
    }),
    isPending: false,
  }),
}));

vi.mock("@/components/common/ConfirmDialog", () => ({
  confirmDialog: vi.fn(async () => true),
}));
vi.mock("@/components/common/Toaster", () => ({ toastOk: vi.fn() }));
vi.mock("@/lib/apiToast", () => ({ toastApiError: vi.fn() }));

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

const EXISTING: AdminAppAd = {
  id: 3,
  slot: "home_top_banner",
  title: "已有顶部广告",
  image_icon: "upload:019jz3k4m5n6p7q8r9s0t1v2w3",
  image_url: "/api/icons/u/019jz3k4m5n6p7q8r9s0t1v2w3",
  image_width: 1920,
  image_height: 240,
  link_type: "none",
  link_url: "",
  open_mode: "new",
  platforms: "all",
  sort_order: 0,
  enabled: true,
  created_at: "",
};

class FakeImage {
  naturalWidth = 1920;
  naturalHeight = 300;
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  set src(_v: string) {
    queueMicrotask(() => this.onload?.());
  }
}

beforeEach(() => {
  state.items = [EXISTING];
  state.created = [];
  state.updated = [];
  vi.stubGlobal("Image", FakeImage);
});

describe("AdsTab 新建广告表单", () => {
  it("已有广告后仍能新建新建项目卡片广告，关闭重开仍可选择广告位", async () => {
    const user = userEvent.setup();
    render(<AdsTab app={APP} />);

    await user.click(screen.getByRole("button", { name: "新建广告" }));
    const slot = screen.getByLabelText("广告位") as HTMLSelectElement;
    expect(slot.value).toBe("home_top_banner");
    expect(Array.from(slot.options).map((o) => o.value)).toEqual(["home_top_banner", "home_create_cards"]);

    await user.selectOptions(slot, "home_create_cards");
    await user.type(screen.getByPlaceholderText("例如：双十一创作活动"), "卡片活动");
    const file = new File(["x"], "card.png", { type: "image/png" });
    fireEvent.change(document.querySelector('input[type="file"]')!, {
      target: { files: [file] },
    });
    await screen.findByText("1920 × 300px");

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(state.created).toHaveLength(1));
    expect(state.created[0]).toMatchObject({ id: 7, payload: { slot: "home_create_cards", title: "卡片活动" } });

    // 第二次打开新建：广告位选择仍然存在且可切换（重置为上一条默认顶部通栏）
    await user.click(screen.getByRole("button", { name: "新建广告" }));
    const slot2 = screen.getByLabelText("广告位") as HTMLSelectElement;
    expect(slot2.value).toBe("home_top_banner");
    await user.selectOptions(slot2, "home_create_cards");
    expect(slot2.value).toBe("home_create_cards");

    // 取消后把筛选切到新建项目卡片，再新建应默认继承当前筛选
    await user.click(screen.getByRole("button", { name: "取消" }));
    await user.selectOptions(screen.getByLabelText("按广告位筛选"), "home_create_cards");
    await user.click(screen.getByRole("button", { name: "新建广告" }));
    const slot3 = screen.getByLabelText("广告位") as HTMLSelectElement;
    expect(slot3.value).toBe("home_create_cards");
    expect(Array.from(slot3.options).map((o) => o.value)).toEqual(["home_top_banner", "home_create_cards"]);

    // 编辑已有广告后再新建：表单回到新建会话的草稿，不残留上一条编辑内容
    await user.click(screen.getByRole("button", { name: "取消" }));
    await user.click(screen.getByRole("button", { name: "编辑" }));
    const slot4 = screen.getByLabelText("广告位") as HTMLSelectElement;
    expect(slot4.value).toBe("home_top_banner");
    expect((screen.getByPlaceholderText("例如：双十一创作活动") as HTMLInputElement).value).toBe("已有顶部广告");
    await user.click(screen.getByRole("button", { name: "取消" }));
    await user.click(screen.getByRole("button", { name: "新建广告" }));
    const slot5 = screen.getByLabelText("广告位") as HTMLSelectElement;
    expect(slot5.value).toBe("home_create_cards");
    expect((screen.getByPlaceholderText("例如：双十一创作活动") as HTMLInputElement).value).toBe("");
  });
});
