import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { BrandTab } from "@/pages/admin/apps/tabs/BrandTab";
import type { AdminAppBrand, AdminAppItem } from "@/types";

const brand: AdminAppBrand = {
  display_name: "示例应用",
  tagline: "",
  intro: "",
  logo_icon: "",
  logo_url: "",
  contact_name: "",
  contact_email: "",
  help_url: "",
  web_url: "",
  wechat_qr_icon: "",
  wechat_qr_url: "",
  qq: "",
  icp_filing: "",
  wangxin_filing: "",
  model_filing: "",
  docs: [
    { key: "terms", title: "用户协议", is_default: true },
    { key: "privacy", title: "隐私政策", is_default: false },
    { key: "recharge", title: "充值服务协议", is_default: true },
    { key: "disclaimer", title: "免责声明", is_default: true },
    { key: "about", title: "关于我们", is_default: true },
  ],
};

vi.mock("@/lib/api", () => ({
  useAdminAppBrandQuery: () => ({ isPending: false, isError: false, data: brand }),
  useSaveAppBrandMutation: () => ({ mutate: vi.fn(), isPending: false }),
  useUploadBrandQrMutation: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useAdminAppBrandDocQuery: () => ({
    isPending: false,
    isError: false,
    data: {
      key: "terms",
      title: "用户协议",
      content: "正文",
      is_default: true,
      default_content: "默认正文",
    },
    refetch: vi.fn(),
  }),
  useSaveAppBrandDocMutation: () => ({ mutate: vi.fn(), isPending: false }),
  useResetAppBrandDocMutation: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@/components/common/IconPicker", () => ({
  IconPicker: () => <div data-testid="icon-picker" />,
}));

const app: AdminAppItem = {
  id: 2,
  slug: "default",
  name: "默认应用",
  description: "",
  status: 1,
  allow_self_issue: true,
  access_mode: "self_service",
  display_name: "示例应用",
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
  has_module: false,
  module_name: "",
};

describe("BrandTab 协议与关于", () => {
  it("渲染 5 列按钮与配置状态，点击打开抽屉", async () => {
    render(<BrandTab app={app} />);
    const row = document.querySelector(".brand-doc-row");
    expect(row?.querySelectorAll("button")).toHaveLength(5);
    expect(screen.getByRole("button", { name: /隐私政策/ }).textContent).toContain("已自定义");
    expect(screen.queryByLabelText("隐私政策")).toBeNull();
    expect(screen.queryByLabelText("服务条款")).toBeNull();
    expect((screen.getByLabelText(/网页端链接/) as HTMLInputElement).value).toBe("");

    await userEvent.click(screen.getByRole("button", { name: /用户协议/ }));
    expect(await screen.findByRole("dialog", { name: "编辑用户协议" })).toBeTruthy();
  });
});
