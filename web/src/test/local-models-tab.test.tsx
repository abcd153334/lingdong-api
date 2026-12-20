import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { LocalModelsTab } from "@/apps/default/LocalModelsTab";
import type {
  AdminLocalModelCatalogItem,
  AdminLocalModelList,
} from "@/apps/default/local-models-api";
import type { AdminAppItem } from "@/types";

/**
 * 本地模型页签：下载路线选择、异步安装进度与闭包禁用。
 *
 * 安装由同步变异步之后，页签不再编排依赖：进度、忙碌态都只认列表响应里的 `installs`，
 * 失败条目不占键，可以直接换源重试。
 */
const state = vi.hoisted(() => ({
  data: { models: [], catalog: [], installs: [], quota: null } as unknown as AdminLocalModelList,
  install: vi.fn(),
}));

vi.mock("@/apps/default/local-models-api", () => ({
  useLocalModelsQuery: () => ({
    data: state.data,
    isPending: false,
    isError: false,
    isFetching: false,
    refetch: vi.fn(),
  }),
  useInstallLocalModelMutation: () => ({ mutateAsync: state.install }),
  useUploadLocalModelMutation: () => ({ mutateAsync: vi.fn() }),
  useUninstallLocalModelMutation: () => ({ mutateAsync: vi.fn() }),
  useSetLocalModelEnabledMutation: () => ({ mutateAsync: vi.fn() }),
}));

vi.mock("@/lib/apiToast", () => ({ toastApiError: vi.fn() }));

const REC: AdminLocalModelCatalogItem = {
  id: "ppOcrV5Rec",
  name: "PP-OCRv5 Mobile Rec",
  displayName: "读取画面中的字幕",
  version: "v5",
  fileName: "ppOcrV5Rec.onnx",
  size: 16_534_782,
  sources: [
    { id: "hfMirrorNet", label: "HF-Mirror.net" },
    { id: "huggingface", label: "Hugging Face" },
  ],
  requires: ["ppOcrV5Det"],
  internal: false,
};

const DET: AdminLocalModelCatalogItem = {
  ...REC,
  id: "ppOcrV5Det",
  name: "PP-OCRv5 Mobile Det",
  displayName: "定位画面中的字幕",
  fileName: "ppOcrV5Det.onnx",
  size: 4_826_518,
  requires: [],
};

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

function list(installs: AdminLocalModelList["installs"]): AdminLocalModelList {
  return {
    models: [],
    catalog: [REC, DET],
    installs,
    quota: { concurrency: 1, job_seconds: 600, daily_minutes: 120 },
  };
}

function rowOf(name: string): HTMLElement {
  const row = screen.getAllByTestId("local-model-row").find((item) => within(item).queryByText(name));
  if (!row) throw new Error(`找不到「${name}」所在行`);
  return row;
}

beforeEach(() => {
  state.install.mockReset();
  state.install.mockResolvedValue({ ok: true, started: true });
  state.data = list([]);
});

describe("本地模型页签 · 下载路线", () => {
  it("默认自动换源，选定路线后按该路线发起安装", async () => {
    const user = userEvent.setup();
    render(<LocalModelsTab app={APP} />);

    const select = screen.getByLabelText("读取画面中的字幕 下载路线") as HTMLSelectElement;
    expect(select.value).toBe("");
    expect(within(select).getByRole("option", { name: "自动（失败自动换源）" })).toBeTruthy();

    await user.click(within(rowOf("读取画面中的字幕")).getByRole("button", { name: "安装" }));
    expect(state.install).toHaveBeenCalledWith({ modelId: "ppOcrV5Rec", sourceId: undefined });

    await user.selectOptions(select, "huggingface");
    await user.click(within(rowOf("读取画面中的字幕")).getByRole("button", { name: "安装" }));
    expect(state.install).toHaveBeenLastCalledWith({
      modelId: "ppOcrV5Rec",
      sourceId: "huggingface",
    });
  });

  it("已安装的模型给「重新安装」", () => {
    state.data = {
      ...list([]),
      models: [
        {
          model_id: "ppOcrV5Rec",
          version: "v5",
          enabled: true,
          volume_path: "ppOcrV5Rec.onnx",
          installed_at: "2026-12-14T00:00:00Z",
        },
      ],
    };
    render(<LocalModelsTab app={APP} />);

    const row = rowOf("读取画面中的字幕");
    expect(within(row).getByRole("button", { name: "重新安装" })).toBeTruthy();
    expect(within(row).getByText("已安装")).toBeTruthy();
  });
});

describe("本地模型页签 · 安装进度", () => {
  it("主模型行显示聚合进度与依赖提示，闭包内模型全部禁用", () => {
    state.data = list([
      {
        modelId: "ppOcrV5Rec",
        modelIds: ["ppOcrV5Det", "ppOcrV5Rec"],
        current: "ppOcrV5Det",
        phase: "downloading",
        received: 5_000_000,
        total: 20_000_000,
      },
    ]);
    render(<LocalModelsTab app={APP} />);

    const progress = screen.getAllByTestId("local-model-progress");
    expect(progress).toHaveLength(2);
    expect(progress[0].textContent).toContain("下载中");
    expect(progress[0].textContent).toContain("25%");
    expect(progress[0].textContent).toContain("正在下载依赖：定位画面中的字幕");
    expect(progress[1].textContent).toContain("随「读取画面中的字幕」安装中");

    for (const name of ["读取画面中的字幕", "定位画面中的字幕"]) {
      const row = rowOf(name);
      for (const button of within(row).getAllByRole("button")) {
        expect((button as HTMLButtonElement).disabled).toBe(true);
      }
      expect((within(row).getByLabelText(`${name} 下载路线`) as HTMLSelectElement).disabled).toBe(
        true,
      );
    }
  });

  it("失败条目显示原因且不锁动作，可换源重试", async () => {
    const user = userEvent.setup();
    state.data = list([
      {
        modelId: "ppOcrV5Rec",
        modelIds: ["ppOcrV5Det", "ppOcrV5Rec"],
        current: "ppOcrV5Rec",
        phase: "failed",
        received: 0,
        total: 20_000_000,
        error: "canvas: 权重下载失败",
      },
    ]);
    render(<LocalModelsTab app={APP} />);

    expect(screen.getByText("安装失败：canvas: 权重下载失败")).toBeTruthy();
    const row = rowOf("读取画面中的字幕");
    const button = within(row).getByRole("button", { name: "安装" }) as HTMLButtonElement;
    expect(button.disabled).toBe(false);

    await user.selectOptions(screen.getByLabelText("读取画面中的字幕 下载路线"), "hfMirrorNet");
    await user.click(button);
    expect(state.install).toHaveBeenCalledWith({ modelId: "ppOcrV5Rec", sourceId: "hfMirrorNet" });
  });
});
