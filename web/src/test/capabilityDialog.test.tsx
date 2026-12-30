import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  getCapability: vi.fn(),
  getFields: vi.fn(),
  save: vi.fn(),
}));

vi.mock("@/pages/admin/model-service/contract/api", () => ({
  adminCapabilityApi: { get: mocks.getCapability, save: mocks.save },
  adminModelFieldsApi: { get: mocks.getFields },
}));

import { CapabilityDialog } from "@/pages/admin/model-service/capability/CapabilityDialog";
import type { AdminModelItem } from "@/types";

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

function model(id: string, name: string): AdminModelItem {
  return { id, display_name: name } as unknown as AdminModelItem;
}

function capability(id: string) {
  return {
    model: id,
    version: 0,
    configured: false,
    rules: { kind: "" },
    suggestions: { kind: "" },
    extra_params: [],
    issues: [],
    contract_version: 1,
  };
}

describe("CapabilityDialog · 打开加载态", () => {
  it("首帧只显示加载，不闪现读取失败", async () => {
    let resolveCapability: (value: unknown) => void = () => {};
    mocks.getCapability.mockReturnValue(
      new Promise((resolve) => {
        resolveCapability = resolve;
      }),
    );
    mocks.getFields.mockResolvedValue({ reasoningPresets: [] });

    render(<CapabilityDialog open model={model("m1", "模型一")} onClose={() => {}} />);

    expect(screen.getByText("正在读取能力规则…")).toBeInTheDocument();
    expect(screen.queryByText("无法读取该模型的能力配置。")).toBeNull();

    await act(async () => {
      resolveCapability(capability("m1"));
      await Promise.resolve();
    });

    expect(screen.queryByText("无法读取该模型的能力配置。")).toBeNull();
  });

  it("存量规则 kind 为空时按建议 kind 正常加载语音面板", async () => {
    mocks.getCapability.mockResolvedValue({
      ...capability("qwen-audio-3.1-tts-flash"),
      configured: true,
      version: 4,
      rules: { kind: "", tts: { voices: [], formats: [{ value: "mp3" }] } },
      suggestions: { kind: "tts", tts: { voices: [], formats: [{ value: "mp3" }] } },
    });
    mocks.getFields.mockResolvedValue({ reasoningPresets: [] });

    render(<CapabilityDialog open model={model("qwen-audio-3.1-tts-flash", "Qwen Audio TTS")} onClose={() => {}} />);
    await act(async () => {
      await Promise.resolve();
    });

    expect(screen.queryByText("该模型的模态不支持能力配置。")).toBeNull();
    expect(screen.getByText("朗读能力")).toBeInTheDocument();
  });

  it("audioCaption 模型加载结构化音频标注面板，不显示不支持提示", async () => {
    mocks.getCapability.mockResolvedValue({
      ...capability("qwen-audio-3.1-captioner"),
      configured: true,
      version: 1,
      rules: {
        kind: "audioCaption",
        audioCaption: {
          formats: [{ value: "mp3" }, { value: "wav" }],
          maxAudioSeconds: 3600,
          async: true,
          audioUrl: true,
        },
      },
      suggestions: { kind: "audioCaption" },
    });
    mocks.getFields.mockResolvedValue({ reasoningPresets: [], languages: [] });

    render(<CapabilityDialog open model={model("qwen-audio-3.1-captioner", "Qwen Audio Captioner")} onClose={() => {}} />);
    await act(async () => {
      await Promise.resolve();
    });

    expect(screen.queryByText("该模型的模态不支持能力配置。")).toBeNull();
    expect(screen.getByText("结构化音频标注能力")).toBeInTheDocument();
    expect(screen.getByText("音频标注模型")).toBeInTheDocument();
  });

  it("切换模型时先回到加载态，不保留上一条表单", async () => {
    mocks.getCapability.mockResolvedValueOnce(capability("m1"));
    mocks.getFields.mockResolvedValue({ reasoningPresets: [] });

    const { rerender } = render(
      <CapabilityDialog open model={model("m1", "模型一")} onClose={() => {}} />,
    );
    await act(async () => {
      await Promise.resolve();
    });

    let resolveB: (value: unknown) => void = () => {};
    mocks.getCapability.mockReturnValueOnce(
      new Promise((resolve) => {
        resolveB = resolve;
      }),
    );
    rerender(<CapabilityDialog open model={model("m2", "模型二")} onClose={() => {}} />);

    expect(screen.getByText("正在读取能力规则…")).toBeInTheDocument();

    await act(async () => {
      resolveB(capability("m2"));
      await Promise.resolve();
    });
  });
});
