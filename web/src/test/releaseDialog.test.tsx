import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";

import { ReleaseDialog } from "@/components/admin/ReleaseDialog";
import { terminalView } from "@/components/admin/release/phaseCopy";
import type { ReleaseCurrent, ReleaseInfo } from "@/types";

/**
 * 版本更新弹窗。
 *
 * 守三件事：
 * 1. **只认后端 phase**：同一份 job 状态在不同 phase 下渲染不同视图，前端不再
 *    自己从 status 推阶段（旧实现的 STAGES/PROGRESS_CUTS 已删除）；
 * 2. 两段式按钮：可更新 →「下载更新」，已就绪 →「重启并更新」，下载中 → 禁用；
 * 3. 失败/清单错误必须说清原因（含逐源诊断），绝不显示成"已是最新"。
 */

function envelope(data: unknown) {
  return new Response(JSON.stringify({ code: 0, message: "success", error_code: "", data }), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

function info(over: Partial<ReleaseInfo> = {}): ReleaseInfo {
  return {
    current: { version: "v2.3.11", node: "n1", mode: "full" },
    phase: "idle",
    agent: { online: true, host: "prod-1", version: "2" },
    manifest: {
      configured: true,
      url: "https://example.com/release.json",
      error_kind: "",
      checked_at: new Date().toISOString(),
      latest: {
        version: "v2.3.12",
        tag: "v2.3.12",
        published_at: "2026-11-30",
        notes: "fix(release): 下载与重启分成两步\nfeat(update): 版本卡常驻更新说明",
        commit: "",
        url: "",
      },
      update_available: true,
      comparable: true,
    },
    update: { can_update: true, blocked_reason: "", active_job: null, last_job: null },
    running_tasks: 0,
    ...over,
  };
}

function stub(payload: ReleaseInfo, cur: Partial<ReleaseCurrent> = {}) {
  const current: ReleaseCurrent = {
    active: null,
    last: null,
    server_time: new Date().toISOString(),
    ...cur,
  };
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("/update/current")) return envelope(current);
    if (url.includes("/check")) return envelope(payload);
    return envelope(payload);
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

function renderDialog(payload: ReleaseInfo, cur: Partial<ReleaseCurrent> = {}) {
  const fetchMock = stub(payload, cur);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <ReleaseDialog open onClose={() => {}} />
    </QueryClientProvider>,
  );
  return { fetchMock, client };
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("ReleaseDialog · 按 phase 渲染", () => {
  it("idle：显示已是最新，不出现下载/重启按钮", async () => {
    renderDialog(info({ phase: "idle" }));
    expect(await screen.findByText("已是最新")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "下载更新" })).toBeNull();
    expect(screen.queryByRole("button", { name: "重启并更新" })).toBeNull();
  });

  it("available：主按钮是下载更新，更新说明常驻卡片", async () => {
    renderDialog(info({ phase: "available" }));
    expect(await screen.findByText("发现新版本")).toBeTruthy();
    expect(screen.getByRole("button", { name: "下载更新" })).toBeTruthy();
    // notes 去掉提交前缀后逐行展示
    expect(screen.getByText("下载与重启分成两步")).toBeTruthy();
    expect(screen.getByText("版本卡常驻更新说明")).toBeTruthy();
  });

  it("preparing：进度条 + 按钮禁用 + 允许关弹窗的说明", async () => {
    renderDialog(
      info({ phase: "preparing", progress: { stage: "prepare", percent: 42 } }),
      {
        active: {
          id: 7,
          target_tag: "v2.3.12",
          status: "building",
          step: "build",
          progress: 25,
          message: "",
          attempt: 1,
          requested_at: "",
        },
      },
    );
    expect(await screen.findByText("正在准备更新")).toBeTruthy();
    expect(screen.getByText(/下载进度/)).toBeTruthy();
    expect(screen.getByText("42%")).toBeTruthy();
    const btn = screen.getByRole("button", { name: "下载中…" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    expect(screen.getByText(/可以关闭弹窗/)).toBeTruthy();
  });

  it("ready：主按钮是重启并更新，并提示先完成进行中的任务", async () => {
    renderDialog(
      info({ phase: "ready", staged: { tag: "v2.3.12", stale: false, job_id: 7 } }),
      {
        active: {
          id: 7,
          target_tag: "v2.3.12",
          status: "staged",
          step: "staged",
          progress: 100,
          message: "",
          attempt: 1,
          requested_at: "",
        },
      },
    );
    expect(await screen.findByText("更新已准备完成")).toBeTruthy();
    expect(screen.getByRole("button", { name: "重启并更新" })).toBeTruthy();
    expect(screen.getByText(/请先完成正在进行的任务/)).toBeTruthy();
    expect(screen.getByText(/已下载 v2\.3\.12/)).toBeTruthy();
    // ready 占着唯一更新位，必须能主动丢弃（不需要等 7 天 TTL）。
    expect(screen.getByRole("button", { name: "丢弃暂存" })).toBeTruthy();
  });

  it("manual_required：不给一键重试，只提供重新读取状态", async () => {
    renderDialog(
      info({
        phase: "manual_required",
        update: {
          can_update: false,
          blocked_reason: "",
          active_job: null,
          last_job: {
            id: 9,
            target_tag: "v2.3.12",
            status: "manual_required",
            step: "interrupted",
            progress: 100,
            message: "",
            failure_code: "interrupted_during_switch",
            attempt: 1,
            requested_at: "",
            finished_at: new Date().toISOString(),
          },
        },
      }),
    );
    expect(await screen.findByText("需要人工处理")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "重试" })).toBeNull();
    expect(screen.getByRole("button", { name: "重新读取状态" })).toBeTruthy();
  });

  it("记录对账：成功任务的 tag 与实际运行版本不一致时提示", async () => {
    renderDialog(
      info({
        phase: "idle",
        agent: { online: true, host: "prod-1", version: "2", current_tag: "v2.3.11" },
        update: {
          can_update: false,
          blocked_reason: "",
          active_job: null,
          last_job: {
            id: 9,
            target_tag: "v2.3.12",
            status: "success",
            step: "success",
            progress: 100,
            message: "",
            attempt: 1,
            requested_at: "",
            finished_at: new Date().toISOString(),
          },
        },
      }),
    );
    expect(await screen.findByText(/实际运行版本/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "重新读取状态" })).toBeTruthy();
  });

  it("ready + stale：提示清单已有更新版本，主按钮变成下载新版本", async () => {
    renderDialog(
      info({ phase: "ready", staged: { tag: "v2.3.12", stale: true, job_id: 7 } }),
      {
        active: {
          id: 7,
          target_tag: "v2.3.12",
          status: "staged",
          step: "staged",
          progress: 100,
          message: "",
          attempt: 1,
          requested_at: "",
        },
      },
    );
    expect(await screen.findByRole("button", { name: "下载新版本" })).toBeTruthy();
    expect(screen.getByText(/清单已有更新版本/)).toBeTruthy();
  });

  it("failed：显示失败原因并给重试入口", async () => {
    renderDialog(
      info({
        phase: "failed",
        update: {
          can_update: false,
          blocked_reason: "",
          active_job: null,
          last_job: {
            id: 9,
            target_tag: "v2.3.12",
            status: "failed",
            step: "failed",
            progress: 100,
            message: "",
            failure_code: "backup_failed",
            attempt: 1,
            requested_at: "",
            finished_at: new Date().toISOString(),
          },
        },
      }),
    );
    expect(await screen.findByText("更新失败")).toBeTruthy();
    expect(screen.getByText(/数据库备份失败/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "重试" })).toBeTruthy();
  });

  it("blocked(manifest)：逐源列出域名，并说明 5xx 不是配置错误", async () => {
    renderDialog(
      info({
        phase: "blocked",
        manifest: {
          configured: true,
          url: "https://raw.githubusercontent.com/o/r/release-manifest/release.json",
          error_kind: "http_status",
          http_status: 503,
          checked_at: new Date().toISOString(),
          update_available: false,
          comparable: true,
          attempts: [
            {
              url: "https://raw.githubusercontent.com/o/r/release-manifest/release.json",
              error_kind: "http_status",
              http_status: 503,
            },
            {
              url: "https://fastly.jsdelivr.net/gh/o/r@release-manifest/release.json",
              error_kind: "http_status",
              http_status: 503,
            },
          ],
        },
        update: { can_update: false, blocked_reason: "manifest_error", active_job: null, last_job: null },
      }),
    );
    expect(await screen.findByText("暂时无法更新")).toBeTruthy();
    expect(screen.getByText("raw.githubusercontent.com")).toBeTruthy();
    expect(screen.getByText("fastly.jsdelivr.net")).toBeTruthy();
    expect(screen.getByText(/上游暂时不可用/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "重新检查" })).toBeTruthy();
  });

  it("blocked(agent_outdated)：告诉运维去哪里升级更新程序", async () => {
    renderDialog(
      info({
        phase: "blocked",
        agent: { online: true, version: "1", outdated: true },
        update: {
          can_update: false,
          blocked_reason: "agent_outdated",
          active_job: null,
          last_job: null,
        },
      }),
    );
    expect((await screen.findAllByText(/版本过旧/)).length).toBeGreaterThan(0);
    // 提示块与补充说明里各出现一次，这里只要求"至少出现过"
    expect(screen.getAllByText(/ld\.sh updater/).length).toBeGreaterThan(0);
  });
});

describe("terminalView · 失败分档", () => {
  const base = {
    id: 1,
    target_tag: "v2.3.12",
    step: "x",
    progress: 100,
    message: "",
    attempt: 1,
    requested_at: "",
  };

  it("成功但带迁移：status=success，语气体现在 message 里（不再走 manual_required）", () => {
    // v2.8.2 起成功的迁移型更新写 StatusSuccess，terminalView 只认 status。
    const v = terminalView({ ...base, status: "success", failure_code: "data_epoch_changed" });
    expect(v.tone).toBe("success");
  });

  it("manual_required + data_epoch_changed = 回滚被放弃，必须按危险处理", () => {
    // 走到这里意味着切换失败后因"数据已迁移"放弃自动回滚，容器可能停在新版
    // 起不来的状态。曾经它显示成绿色的"已完成"，而站点可能是 502。
    const v = terminalView({ ...base, status: "manual_required", failure_code: "data_epoch_changed" });
    expect(v.tone).toBe("danger");
    expect(v.note).toMatch(/服务|确认|日志/);
  });

  it("manual_required + interrupted_rollback = 回滚中断（不是更新中断）", () => {
    const v = terminalView({
      ...base,
      status: "manual_required",
      failure_code: "interrupted_during_switch",
      step: "interrupted_rollback",
    });
    expect(v.title).toBe("回滚中断");
  });

  it("rolled_back + rollback_result=ok 是警告而不是危险", () => {
    const v = terminalView({ ...base, status: "rolled_back", rollback_result: "ok" });
    expect(v.tone).toBe("warning");
  });

  it("未知失败码兜底到「查看服务器日志」", () => {
    const v = terminalView({ ...base, status: "failed", failure_code: "weird" });
    expect(v.note).toMatch(/服务器日志/);
  });

  it("switch_failed 只描述原因，不再把「已自动回滚」写进文案", () => {
    // 结果由 status 表达：rolled_back 才是「已回滚」，失败态不能说已回滚。
    const v = terminalView({ ...base, status: "failed", failure_code: "switch_failed" });
    expect(v.note).toMatch(/启动失败/);
    expect(v.note).not.toMatch(/已自动回滚/);
  });

  it("manual_required + rollback_failed 走「回滚也失败」的危险文案", () => {
    const v = terminalView({ ...base, status: "manual_required", failure_code: "rollback_failed" });
    expect(v.tone).toBe("danger");
    expect(v.note).toMatch(/回滚也失败/);
  });
});
