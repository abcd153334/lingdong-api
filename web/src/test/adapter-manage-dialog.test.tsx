import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";

import { AdapterManageDialog } from "@/pages/admin/model-service/AdapterManageDialog";
import type { AdapterInfo, AdapterSpecImpact, AdapterSpecItem } from "@/types";

const h = vi.hoisted(() => ({
  detail: null as AdapterSpecItem | null,
  impact: null as AdapterSpecImpact | null,
  updateArgs: [] as { id: number; body: Record<string, unknown> }[],
  deleteArgs: [] as number[],
}));

const adapter: AdapterInfo = {
  id: "spec:my-gw",
  name: "spec:my-gw",
  label: "我的网关",
  vendor: "openai",
  icon_url: "",
  caps: ["text"],
  status: 1,
  source: "custom",
  editable: true,
  deletable: true,
  spec_id: 7,
  version: 3,
  channel_count: 0,
  endpoints: ["chat/completions"],
};

const detail = (over: Partial<AdapterSpecItem> = {}): AdapterSpecItem => ({
  id: 7,
  slug: "my-gw",
  label: "我的网关",
  vendor: "openai",
  adapter_id: "spec:my-gw",
  icon: "builtin:openai-gpt",
  icon_url: "/api/icons/b/openai-gpt?v=1",
  status: 1,
  version: 3,
  endpoints: ["chat/completions"],
  caps: ["text"],
  channel_count: 0,
  owner_id: 1,
  warnings: [],
  updated_at: "2026-12-06T00:00:00Z",
  spec: {
    slug: "my-gw",
    label: "旧名称",
    endpoints: { "chat/completions": { path: "/v1/chat/completions", passthrough: true } },
  },
  ...over,
});

vi.mock("@/lib/api", () => ({
  useAdminAdapterSpecQuery: () => ({
    data: h.detail ? { item: h.detail } : undefined,
    isLoading: false,
    isError: false,
    error: null,
    refetch: vi.fn(),
  }),
  useAdapterSpecImpactQuery: () => ({
    data: h.impact ? { impact: h.impact } : undefined,
    isLoading: false,
    isError: false,
    error: null,
    refetch: vi.fn(),
  }),
  useUpdateAdapterSpecMutation: () => ({
    isPending: false,
    mutate: (vars: { id: number; body: Record<string, unknown> }) => {
      h.updateArgs.push(vars);
    },
  }),
  useDeleteAdapterSpecMutation: () => ({
    isPending: false,
    mutate: (id: number) => {
      h.deleteArgs.push(id);
    },
  }),
  useAdminIconsQuery: () => ({
    data: { builtin: [], uploaded: [] },
    isLoading: false,
    isError: false,
    error: null,
    refetch: vi.fn(),
  }),
  useUploadIconMutation: () => ({ mutateAsync: vi.fn(), isPending: false }),
}));

vi.mock("sonner", () => ({ toast: Object.assign(vi.fn(), { error: vi.fn(), success: vi.fn() }) }));
vi.mock("@/components/common/ConfirmDialog", () => ({ confirmDialog: vi.fn(async () => true) }));

beforeEach(() => {
  h.detail = detail();
  h.impact = { channel_count: 0, channels: [], models: [], missing_endpoints: [] };
  h.updateArgs = [];
  h.deleteArgs = [];
});

const renderDialog = () =>
  render(<AdapterManageDialog adapter={adapter} onClose={() => {}} />);

describe("AdapterManageDialog", () => {
  it("保存时提交名称、状态、版本、代码与图标", () => {
    renderDialog();

    const nameInput = screen
      .getAllByLabelText(/名称/)
      .find((el) => el.tagName === "INPUT") as HTMLInputElement;
    fireEvent.change(nameInput, { target: { value: "新名称" } });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    expect(h.updateArgs).toHaveLength(1);
    const { id, body } = h.updateArgs[0];
    expect(id).toBe(7);
    expect(body.label).toBe("新名称");
    expect(body.status).toBe(1);
    expect(body.version).toBe(3);
    expect(body.icon).toBe("builtin:openai-gpt");
    expect(body.spec).toEqual(h.detail?.spec);
  });

  it("代码不是合法 JSON 时不发保存请求，并显示错误", () => {
    renderDialog();

    const code = screen
      .getAllByLabelText(/适配器代码/)
      .find((el) => el.tagName === "TEXTAREA") as HTMLTextAreaElement;
    fireEvent.change(code, {
      target: { value: "{bad" },
    });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    expect(h.updateArgs).toHaveLength(0);
    expect(screen.getByText(/代码不是合法 JSON/)).toBeTruthy();
  });

  it("仍有渠道引用时删除按钮禁用", () => {
    h.impact = {
      channel_count: 1,
      channels: [{ id: 11, name: "主线路", status: 1, icon_url: "" }],
      models: [],
      missing_endpoints: [],
    };
    renderDialog();

    const del = screen.getByRole("button", { name: "删除适配器" }) as HTMLButtonElement;
    expect(del.disabled).toBe(true);
    expect(screen.getByText(/仍有 1 个渠道引用/)).toBeTruthy();
  });
});
