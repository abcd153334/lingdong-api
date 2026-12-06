import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { OperationsTab } from "@/apps/default/OperationsTab";
import type { AdminAppItem, AdminAppOperations } from "@/types";

const state = vi.hoisted(() => ({
  view: {
    mode: "off",
    min_group: "",
    group_upgrade_enabled: true,
    groups: [{ name: "vip", threshold: 100_000_000 }],
  } as AdminAppOperations,
  mutate: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  useAdminAppOperationsQuery: () => ({ data: state.view, isPending: false, isError: false }),
  useSaveAppOperationsMutation: () => ({
    mutate: (payload: { payload: { mode: AdminAppOperations["mode"]; min_group: string } }, opts?: { onSuccess?: (v: AdminAppOperations) => void }) => {
      state.mutate(payload);
      opts?.onSuccess?.({ ...state.view, ...payload.payload });
    },
    isPending: false,
  }),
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

beforeEach(() => {
  state.mutate.mockClear();
  state.view = {
    mode: "off",
    min_group: "",
    group_upgrade_enabled: true,
    groups: [{ name: "vip", threshold: 100_000_000 }],
  };
});

describe("运营页 · 自定义模型", () => {
  it("选全部开放后保存，payload 只含 mode/min_group", async () => {
    const user = userEvent.setup();
    render(<OperationsTab app={APP} />);

    expect(screen.getByText("本页已保存")).toBeTruthy();
    await user.selectOptions(screen.getByLabelText(/使用范围/), "all");
    expect(screen.getByText("本页有未保存改动")).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "保存本页" }));
    expect(state.mutate).toHaveBeenCalledTimes(1);
    expect(state.mutate.mock.calls[0][0]).toEqual({
      id: 7,
      payload: { mode: "all", min_group: "" },
    });
    expect(screen.getByText("本页已保存")).toBeTruthy();
  });

  it("按用户组开放时显示最低用户组并按所选提交", async () => {
    const user = userEvent.setup();
    render(<OperationsTab app={APP} />);

    await user.selectOptions(screen.getByLabelText(/使用范围/), "group");
    expect(screen.getByLabelText(/最低用户组/)).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "保存本页" }));
    expect(state.mutate.mock.calls[0][0]).toEqual({
      id: 7,
      payload: { mode: "group", min_group: "vip" },
    });
  });

  it("分组升级未开启时不能选按用户组，并给出提示", () => {
    state.view = {
      mode: "off",
      min_group: "",
      group_upgrade_enabled: false,
      groups: [],
    };
    render(<OperationsTab app={APP} />);

    expect(screen.queryByRole("option", { name: "按用户组开放" })).toBeNull();
    expect(screen.getByText(/未开启用户分组升级/)).toBeTruthy();
  });
});
