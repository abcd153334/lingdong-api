import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { ApiError } from "@/lib/apiClient";

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  createVersion: vi.fn(),
  update: vi.fn(),
  uploadPackage: vi.fn(),
  uploadIcon: vi.fn(),
  status: vi.fn(),
  deleteVersion: vi.fn(),
}));

vi.mock("@/apps/default/plugins-api", () => ({
  useUploadContentPackageMutation: () => ({ mutateAsync: mocks.uploadPackage, isPending: false }),
  useUploadContentIconMutation: () => ({ mutateAsync: mocks.uploadIcon, isPending: false }),
  useCreateContentPackageMutation: () => ({ mutateAsync: mocks.create, isPending: false }),
  useCreateContentPackageVersionMutation: () => ({
    mutateAsync: mocks.createVersion,
    isPending: false,
  }),
  useUpdateContentPackageMutation: () => ({ mutateAsync: mocks.update, isPending: false }),
  useDeleteContentPackageVersionMutation: () => ({
    mutateAsync: mocks.deleteVersion,
    isPending: false,
  }),
  useContentPackageStatusMutation: () => ({ mutateAsync: mocks.status, isPending: false }),
}));

import { PluginEditDialog, PluginUploadDialog } from "@/apps/default/PluginDialogs";
import type {
  ContentPackageAsset,
  ContentPackageGroup,
} from "@/apps/default/plugins-types";

const ASSET: ContentPackageAsset = {
  asset: "asset:m1",
  media_id: "m1",
  url: "/api/apps/default/assets/m1",
  mime: "application/zip",
  size: 2048,
  sha256: "a".repeat(64),
  file_name: "canvas-1.2.0.zip",
  detected: {
    kind: "skill",
    slug: "canvas",
    version: "1.2.0",
    display_name: "画布技能",
    description: "说明",
    author: "作者",
  },
};

const GROUP: ContentPackageGroup = {
  key: "skill:canvas",
  kind: "skill",
  slug: "canvas",
  display_name: "画布技能",
  description: "说明",
  author: "作者",
  icon_url: "",
  status: "published",
  latest_version: "1.0.0",
  version_count: 1,
  size: 2048,
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
  versions: [
    {
      id: "v1",
      version: "1.0.0",
      platform: "all",
      size: 2048,
      sha256: "a".repeat(64),
      file_name: "canvas-1.0.0.zip",
      status: 2,
      created_at: "2026-12-01T00:00:00Z",
      download_url: "/api/apps/default/assets/m1",
    },
  ],
};

function zipInput(container: HTMLElement): HTMLInputElement {
  return container.querySelector('input[accept=".zip"]') as HTMLInputElement;
}

describe("插件弹窗", () => {
  it("上传弹窗：实体上传按钮 + 选包后可编辑版本并提交", async () => {
    mocks.uploadPackage.mockResolvedValue(ASSET);
    mocks.create.mockResolvedValue(GROUP);
    const user = userEvent.setup();
    const { container } = render(
      <PluginUploadDialog appId={7} open onClose={vi.fn()} />,
    );

    expect(screen.getByRole("button", { name: /选择插件包/ })).toBeTruthy();
    await user.upload(
      zipInput(container),
      new File(["PK"], "canvas-1.2.0.zip", { type: "application/zip" }),
    );

    const version = (await screen.findByDisplayValue("1.2.0")) as HTMLInputElement;
    expect(version.disabled).toBe(false);
    await user.clear(version);
    await user.type(version, "1.2.1");
    await user.click(screen.getByRole("button", { name: "保存并发布" }));

    expect(mocks.create).toHaveBeenCalledWith({
      asset_id: "m1",
      platform: "all",
      version: "1.2.1",
      publish: true,
    });
  });

  it("上传弹窗：服务端字段错误就地标红且不关闭", async () => {
    mocks.uploadPackage.mockResolvedValue(ASSET);
    mocks.create.mockRejectedValue(
      new ApiError(400, "该版本已存在", "invalid_param", { field: "version" }),
    );
    const user = userEvent.setup();
    const { container } = render(
      <PluginUploadDialog appId={7} open onClose={vi.fn()} />,
    );
    await user.upload(
      zipInput(container),
      new File(["PK"], "canvas-1.2.0.zip", { type: "application/zip" }),
    );
    await user.click(await screen.findByRole("button", { name: "保存并发布" }));

    expect(await screen.findByText("该版本已存在")).toBeTruthy();
    expect(screen.getByRole("button", { name: "保存并发布" })).toBeTruthy();
  });

  it("编辑弹窗：版本字段对所有类型都可编辑（服务端会写入包内清单）", async () => {
    const user = userEvent.setup();
    mocks.uploadPackage.mockResolvedValue(ASSET);
    const skillView = render(
      <PluginEditDialog appId={7} group={GROUP} onClose={vi.fn()} />,
    );
    await user.upload(
      zipInput(skillView.container),
      new File(["PK"], "canvas-1.2.0.zip", { type: "application/zip" }),
    );
    const skillVersion = (await screen.findByDisplayValue("1.2.0")) as HTMLInputElement;
    expect(skillVersion.disabled).toBe(false);
    skillView.unmount();

    const nodeGroup: ContentPackageGroup = {
      ...GROUP,
      key: "node:demo",
      kind: "node",
      slug: "demo",
      display_name: "演示节点",
    };
    const nodeAsset: ContentPackageAsset = {
      ...ASSET,
      detected: { ...ASSET.detected, kind: "node", slug: "demo", display_name: "演示节点" },
    };
    mocks.uploadPackage.mockResolvedValue(nodeAsset);
    const nodeView = render(
      <PluginEditDialog appId={7} group={nodeGroup} onClose={vi.fn()} />,
    );
    await user.upload(
      zipInput(nodeView.container),
      new File(["PK"], "demo-1.2.0.zip", { type: "application/zip" }),
    );
    const nodeVersion = (await screen.findByDisplayValue("1.2.0")) as HTMLInputElement;
    expect(nodeVersion.disabled).toBe(false);
  });

  it("图标头像点击会唤起隐藏的文件选择", async () => {
    const user = userEvent.setup();
    const clickSpy = vi
      .spyOn(HTMLInputElement.prototype, "click")
      .mockImplementation(() => undefined);
    render(<PluginUploadDialog appId={7} open onClose={vi.fn()} />);

    await user.click(screen.getByRole("button", { name: "上传插件图标" }));
    expect(clickSpy).toHaveBeenCalled();
    clickSpy.mockRestore();
  });
});
