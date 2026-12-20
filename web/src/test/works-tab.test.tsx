import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { WorksTab } from "@/apps/default/WorksTab";
import type { AdminWorkItem, AdminWorkList } from "@/apps/default/works-types";
import type { AdminAppItem } from "@/types";

const { LIST } = vi.hoisted(() => {
  const pending: AdminWorkItem = {
    id: "01M9J4QNN9XFXGMN44D9A46HZ4",
    title: "待审作品",
    category_id: "drama",
    category_name: "短剧",
    author_name: "alice",
    status: "pending" as const,
    cover_path: "/api/admin/apps/7/works/01M9J4QNN9XFXGMN44D9A46HZ4/assets/cover",
    video_path: "/api/admin/apps/7/works/01M9J4QNN9XFXGMN44D9A46HZ4/assets/video",
    description: "一句话描述",
    project_name: "示例项目",
    project_size_bytes: 10485760,
    schema_version: 1,
    clone_count: 3,
    created_at: "2026-12-11T10:00:00Z",
    submitted_at: "2026-12-11T10:05:00Z",
    published_at: null,
  };
  const approved: AdminWorkItem = {
    ...pending,
    id: "01M9J4QNN9XFXGMN44D9A46HZ5",
    title: "已通过作品",
    status: "approved",
    published_at: "2026-12-11T11:00:00Z",
  };
  return {
    LIST: { page: 1, page_size: 24, total: 2, list: [pending, approved] } satisfies AdminWorkList,
  };
});

const reviewMutate = vi.hoisted(() => vi.fn());

vi.mock("@/apps/default/works-api", () => ({
  useAdminWorksQuery: () => ({ data: LIST, isPending: false, isError: false, refetch: vi.fn() }),
  useReviewWorkMutation: () => ({ mutateAsync: reviewMutate }),
  useDeleteWorkMutation: () => ({ mutateAsync: vi.fn() }),
  mediaUrl: (path: string) => (path ? `https://api.example.com${path}` : ""),
}));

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

describe("分享作品页签", () => {
  it("卡片以封面为主图，媒体地址经 API 基址解析", () => {
    render(<WorksTab app={APP} />);

    expect(screen.getAllByTestId("work-card")).toHaveLength(2);
    const cover = screen.getByAltText("待审作品") as HTMLImageElement;
    expect(cover.getAttribute("src")).toBe(
      "https://api.example.com/api/admin/apps/7/works/01M9J4QNN9XFXGMN44D9A46HZ4/assets/cover",
    );
    // 待审作品：头像按钮齐全（详情/通过/驳回）
    expect(screen.getByRole("button", { name: "通过「待审作品」" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "驳回「待审作品」" })).toBeTruthy();
    // 已通过作品：只有下架，没有通过/驳回
    expect(screen.getByRole("button", { name: "下架「已通过作品」" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "通过「已通过作品」" })).toBeNull();
  });

  it("封面加载失败时显示占位块而不是破图", () => {
    render(<WorksTab app={APP} />);
    const cover = screen.getByAltText("待审作品");
    fireEvent.error(cover);
    expect(screen.getByText("无封面")).toBeTruthy();
  });

  it("详情弹窗展示视频（封面作 poster）与审核信息", async () => {
    const user = userEvent.setup();
    render(<WorksTab app={APP} />);

    await user.click(screen.getByRole("button", { name: "查看「待审作品」详情" }));

    const video = screen.getByTestId("work-video") as HTMLVideoElement;
    expect(video.getAttribute("src")).toBe(
      "https://api.example.com/api/admin/apps/7/works/01M9J4QNN9XFXGMN44D9A46HZ4/assets/video",
    );
    expect(video.getAttribute("poster")).toBe(
      "https://api.example.com/api/admin/apps/7/works/01M9J4QNN9XFXGMN44D9A46HZ4/assets/cover",
    );
    const detail = screen.getByTestId("work-detail");
    expect(detail).toBeTruthy();
    expect(within(detail).getByText("示例项目")).toBeTruthy();
    expect(within(detail).getByText("10.00 MB")).toBeTruthy();
  });

  it("详情里点「通过」执行审核流转", async () => {
    const user = userEvent.setup();
    render(<WorksTab app={APP} />);

    await user.click(screen.getByRole("button", { name: "查看「待审作品」详情" }));
    await user.click(screen.getByRole("button", { name: "通过" }));

    expect(reviewMutate).toHaveBeenCalledWith({
      id: "01M9J4QNN9XFXGMN44D9A46HZ4",
      status: "approved",
      reason: undefined,
    });
  });
});
