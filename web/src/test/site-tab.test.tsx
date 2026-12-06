import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { SiteTab } from "@/apps/default/SiteTab";
import type { AdminAppItem, AdminAppSite } from "@/types";

const SITE = vi.hoisted<AdminAppSite>(() => ({
  app_id: 7,
  slug: "default",
  enabled: true,
  brand: { name: "灵动视频", tagline: "AI 分镜", description: "", logo_url: "", contact_email: "hi@example.com" },
  favicon_url: "",
  hero: { video_url: "", video_poster_url: "", image_url: "", preview_url: "" },
  demo: { video_url: "", video_poster_url: "" },
  gallery: [],
  tutorials: [],
  nav_links: [],
  download: { windows_url: "", windows_url_effective: "", mac_url: "", version: "", release_notes: "" },
  seo: { title: "", description: "", og_image_url: "" },
  contact: { qq_group: "", qq_support: "", qr_url: "" },
  filing: { icp: "", police: "" },
  images: [],
}));

const saveMutate = vi.hoisted(() => vi.fn());

vi.mock("@/lib/api", () => ({
  useAdminAppSiteQuery: () => ({ data: SITE, isPending: false, isError: false }),
  useSaveAppSiteMutation: () => ({ mutate: saveMutate, isPending: false }),
  useUploadAppSiteAssetMutation: () => ({ mutateAsync: vi.fn() }),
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

describe("官网配置分区", () => {
  it("顶部为 6 个 TAB，切换只显示对应分组", async () => {
    const user = userEvent.setup();
    render(<SiteTab app={APP} />);

    for (const name of ["通用", "首屏", "演示与作品", "教程与导航", "下载", "页面配图"]) {
      expect(screen.getByRole("tab", { name })).toBeTruthy();
    }
    // 默认「通用」：联系方式 / SEO / 备案集中在这里
    expect(screen.getByLabelText("QQ 群")).toBeTruthy();
    expect(screen.getByLabelText(/SEO 标题/)).toBeTruthy();
    expect(screen.queryByText("首屏背景视频")).toBeNull();

    await user.click(screen.getByRole("tab", { name: "首屏" }));
    expect(screen.getByText("首屏背景视频")).toBeTruthy();
    // 视频封面输入已移除：统一由官网截首帧
    expect(screen.queryByText("首屏视频封面")).toBeNull();
    expect(screen.queryByLabelText("QQ 群")).toBeNull();
  });

  it("修改任一分组都进入未保存态，还原后归零", async () => {
    const user = userEvent.setup();
    render(<SiteTab app={APP} />);

    expect(screen.getByText("本页已保存")).toBeTruthy();

    await user.type(screen.getByLabelText(/SEO 标题/), "灵动视频");
    expect(screen.getByText("本页有未保存改动")).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "还原本页" }));
    expect(screen.getByText("本页已保存")).toBeTruthy();
  });

  it("保存本页只提交当前页签字段，不动其它页签", async () => {
    saveMutate.mockClear();
    const user = userEvent.setup();
    render(<SiteTab app={APP} />);

    await user.type(screen.getByLabelText(/SEO 标题/), "灵动视频");
    await user.click(screen.getByRole("button", { name: "保存本页" }));

    expect(saveMutate).toHaveBeenCalledTimes(1);
    const payload = saveMutate.mock.calls[0][0].payload as {
      seo: { title: string };
      hero: { video_url: string };
    };
    expect(payload.seo.title).toBe("灵动视频");
    expect(payload.hero).toEqual(SITE.hero);
  });
});
