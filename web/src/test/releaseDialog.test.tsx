import { render, screen, cleanup } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ReleaseDialog,
  cleanNote,
  failedStageIndex,
  needReloadAfter,
  noteLinesOf,
  stageIndex,
  terminalView,
} from "@/components/admin/ReleaseDialog";
import { releasePollDelay } from "@/lib/api";
import type { ReleaseCurrent, ReleaseInfo, ReleaseJob } from "@/types";

/**
 * 版本与更新弹窗。
 *
 * 守两件事：
 * 1. 失败绝不能显示成已是最新（清单抓不到、地址没配、字段非法都要给原因）；
 * 2. **进度只信 `current`** —— 它说没有进行中就是没有，不许回落到 5 分钟前的
 *    快照。那条回落正是线上"更新完成后进度变 0、状态卡死"的根因。
 */

function envelope(data: unknown) {
  return new Response(JSON.stringify({ code: 0, message: "success", error_code: "", data }), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

function job(over: Partial<ReleaseJob> = {}): ReleaseJob {
  return {
    id: 1,
    target_tag: "v2.2.0",
    status: "success",
    step: "success",
    progress: 100,
    message: "已更新到 v2.2.0",
    attempt: 1,
    requested_at: "2026-11-18T10:00:00Z",
    finished_at: "2026-11-18T10:05:00Z",
    ...over,
  };
}

function base(over: Partial<ReleaseInfo> = {}): ReleaseInfo {
  return {
    current: { version: "v2.1.0", node: "n1", mode: "full" },
    agent: { online: true, host: "prod-1", current_tag: "v2.1.0", seen_ago_sec: 3 },
    manifest: {
      configured: true,
      url: "https://example.com/release.json",
      error_kind: "",
      checked_at: "2026-11-18T10:00:00Z",
      latest: {
        version: "v2.2.0",
        tag: "v2.2.0",
        published_at: "2026-11-18",
        notes: "修复一处计费口径",
        commit: "",
        url: "",
      },
      update_available: true,
      comparable: true,
    },
    update: {
      can_update: true,
      blocked_reason: "",
      active_job: null,
      last_job: null,
    },
    running_tasks: 0,
    ...over,
  };
}

type Stub = {
  current?: Partial<ReleaseCurrent>;
  /** 让 `/update/current` 从第 N 次请求起返回 502，模拟切换容器。 */
  currentFailsFrom?: number;
};

function stub(info: ReleaseInfo, opt: Stub = {}) {
  const cur: ReleaseCurrent = {
    active: null,
    last: null,
    server_time: "2026-11-18T10:00:00Z",
    ...opt.current,
  };
  let hits = 0;
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("/admin/system/release/update/cancel")) return envelope({ canceled: true });
    if (url.includes("/admin/system/release/update/current")) {
      hits += 1;
      if (opt.currentFailsFrom && hits >= opt.currentFailsFrom) {
        return new Response("<html>502 Bad Gateway</html>", { status: 502 });
      }
      return envelope(cur);
    }
    if (url.includes("/admin/system/release/check")) return envelope(info);
    return envelope(info);
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

let client: QueryClient | null = null;

function renderDialog(info: ReleaseInfo, opt: Stub = {}) {
  const fetchMock = stub(info, opt);
  client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  const view = render(
    <QueryClientProvider client={client}>
      <ReleaseDialog open onClose={() => {}} />
    </QueryClientProvider>,
  );
  return { ...view, fetchMock };
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  client?.clear();
  client = null;
});

describe("ReleaseDialog", () => {
  it("未配置清单时说明该去哪里配，而不是显示已是最新", async () => {
    renderDialog(
      base({
        manifest: {
          configured: false,
          url: "",
          error_kind: "not_configured",
          update_available: false,
          comparable: true,
        },
      }),
    );
    expect(await screen.findByText(/还没有填写发布清单地址/)).toBeTruthy();
    expect(screen.queryByText("已是最新")).toBeNull();
  });

  it("检查失败时显示原因，绝不显示已是最新", async () => {
    renderDialog(
      base({
        manifest: {
          configured: true,
          url: "https://example.com/r.json",
          error_kind: "timeout",
          checked_at: "2026-11-18T10:00:00Z",
          update_available: false,
          comparable: true,
        },
        update: { can_update: false, blocked_reason: "manifest_error", active_job: null, last_job: null },
      }),
    );
    expect(await screen.findByText(/检查更新失败/)).toBeTruthy();
    expect(screen.getByText(/连接超时/)).toBeTruthy();
    expect(screen.queryByText("已是最新")).toBeNull();
    // 拿不到最新版本时不能画「当前 → —」：那个箭头右侧什么都没有，只会让人以为坏了
    expect(document.querySelector(".rel-arrow")).toBeNull();
    expect(screen.queryByText("—")).toBeNull();
  });

  it("多个源都失败时逐源列出域名，区分「本机出不了网」与「某个源被挡」", async () => {
    renderDialog(
      base({
        manifest: {
          configured: true,
          url: "https://raw.githubusercontent.com/o/r/release-manifest/release.json",
          error_kind: "http_status",
          http_status: 503,
          checked_at: "2026-11-18T10:00:00Z",
          source: "https://fastly.jsdelivr.net/gh/o/r@release-manifest/release.json",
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
          update_available: false,
          comparable: true,
        },
        update: { can_update: false, blocked_reason: "manifest_error", active_job: null, last_job: null },
      }),
    );
    expect(await screen.findByText(/检查更新失败/)).toBeTruthy();
    // 两个域名都要出现：这是"该去修哪个源"的唯一线索
    expect(screen.getByText("raw.githubusercontent.com")).toBeTruthy();
    expect(screen.getByText("fastly.jsdelivr.net")).toBeTruthy();
    // 5xx 要明确说成"上游暂时不可用"，否则会被当成地址填错
    expect(screen.getByText(/上游暂时不可用/)).toBeTruthy();
  });

  it("主源失败、备用源顶上时说明来源，避免被读成「没有新版本」", async () => {
    renderDialog(
      base({
        manifest: {
          configured: true,
          url: "https://raw.githubusercontent.com/o/r/release-manifest/release.json",
          error_kind: "",
          checked_at: "2026-11-18T10:00:00Z",
          source: "https://fastly.jsdelivr.net/gh/o/r@release-manifest/release.json",
          attempts: [
            {
              url: "https://raw.githubusercontent.com/o/r/release-manifest/release.json",
              error_kind: "http_status",
              http_status: 503,
            },
            {
              url: "https://fastly.jsdelivr.net/gh/o/r@release-manifest/release.json",
              error_kind: "",
            },
          ],
          latest: {
            version: "v2.3.10",
            tag: "v2.3.10",
            published_at: "2026-11-30",
            notes: "",
            commit: "",
            url: "",
          },
          update_available: true,
          comparable: true,
        },
      }),
    );
    expect(await screen.findByText(/由备用源/)).toBeTruthy();
    // 备用源是 jsDelivr，提示里必须写出它的域名，否则运维不知道数据从哪来
    expect(screen.getByText(/fastly\.jsdelivr\.net/)).toBeTruthy();
  });

  it("本次检查失败但上次成功过：继续显示那个版本，并注明是上次检查到的", async () => {
    renderDialog(
      base({
        manifest: {
          configured: true,
          url: "https://example.com/r.json",
          error_kind: "network",
          checked_at: "2026-11-18T10:00:00Z",
          latest: {
            version: "v2.2.0",
            tag: "v2.2.0",
            published_at: "2026-11-18",
            notes: "修复一处计费口径",
            commit: "",
            url: "",
          },
          latest_stale: true,
          latest_seen_at: "2026-11-18T08:00:00Z",
          update_available: false,
          comparable: false,
        },
        update: { can_update: false, blocked_reason: "manifest_error", active_job: null, last_job: null },
      }),
    );
    expect(await screen.findByText("上次检查到")).toBeTruthy();
    expect(screen.getByText("v2.2.0")).toBeTruthy();
    // 结论仍必须是"检查失败"，不能因为有个旧版本号就变成"有新版本"
    expect(screen.getByText("检查失败")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "立即更新" })).toBeNull();
  });

  it("有更新时：版本对比 + 带版本号的更新内容清单", async () => {
    renderDialog(
      base({
        manifest: {
          configured: true,
          url: "https://example.com/release.json",
          error_kind: "",
          checked_at: "2026-11-18T10:00:00Z",
          latest: {
            version: "v2.2.0",
            tag: "v2.2.0",
            published_at: "2026-11-18",
            notes: "fix(update): 修复一处计费口径\nfeat: 新增批量导入",
            commit: "",
            url: "",
          },
          update_available: true,
          comparable: true,
        },
      }),
    );
    expect(await screen.findByText("有新版本")).toBeTruthy();
    expect(screen.getByText("v2.2.0")).toBeTruthy();
    // 标题必须写清"这是哪个版本的说明"，否则读完不知道看的是哪一版
    expect(screen.getByText("v2.2.0 更新内容")).toBeTruthy();
    // 内容一条一行，前缀已剥掉
    expect(screen.getByText("修复一处计费口径")).toBeTruthy();
    expect(screen.getByText("新增批量导入")).toBeTruthy();
    expect(screen.queryByText(/fix\(update\)/)).toBeNull();
    // 能升的时候箭头必须在，否则"当前 → 最新"读不出来
    expect(document.querySelector(".rel-arrow")).toBeTruthy();
  });

  it("已是最新时不显示更新按钮", async () => {
    renderDialog(
      base({
        manifest: {
          configured: true,
          url: "https://example.com/r.json",
          error_kind: "",
          checked_at: "2026-11-18T10:00:00Z",
          latest: { version: "v2.1.0", tag: "v2.1.0", published_at: "", notes: "", commit: "", url: "" },
          update_available: false,
          comparable: true,
        },
        update: { can_update: false, blocked_reason: "no_update", active_job: null, last_job: null },
      }),
    );
    expect(await screen.findByText("已是最新")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "立即更新" })).toBeNull();
    // 版本已经一致，不再画一个 "v2.1.0 → v2.1.0" 的箭头
    expect(document.querySelector(".rel-arrow")).toBeNull();
  });

  it("更新程序离线时按钮禁用并说明怎么装", async () => {
    renderDialog(
      base({
        agent: { online: false },
        update: { can_update: false, blocked_reason: "agent_offline", active_job: null, last_job: null },
      }),
    );
    const btn = (await screen.findByRole("button", { name: "立即更新" })) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    expect(screen.getByText(/ld\.sh updater/)).toBeTruthy();
  });

  // 回归：线上真实故障。`last` 是"最近一条终态任务、没有时间窗口"，
  // 曾经一次成功更新就让弹窗永久停在"刚完成"分支，把更新按钮与重新检查全部吞掉。
  it("上次更新成功但已经是旧版本时，仍然给出立即更新与重新检查", async () => {
    renderDialog(
      base({
        update: {
          can_update: true,
          blocked_reason: "",
          active_job: null,
          last_job: job({ id: 9, target_tag: "v2.1.0", finished_at: "2026-11-10T10:05:00Z" }),
        },
      }),
      { current: { active: null, last: job({ id: 9, target_tag: "v2.1.0", finished_at: "2026-11-10T10:05:00Z" }) } },
    );
    expect(await screen.findByRole("button", { name: "立即更新" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "检查更新" })).toBeTruthy();
    // 那次更新比这份 JS 老得多，不该再提示刷新页面
    expect(screen.queryByRole("button", { name: "刷新页面" })).toBeNull();
  });

  it("刚更新完成时主按钮是刷新页面，且不再显示立即更新", async () => {
    const now = new Date().toISOString();
    const done = job({ id: 10, target_tag: "v2.1.0", requested_at: now, started_at: now, finished_at: now });
    renderDialog(
      base({
        manifest: {
          configured: true,
          url: "https://example.com/r.json",
          error_kind: "",
          checked_at: now,
          latest: { version: "v2.1.0", tag: "v2.1.0", published_at: "", notes: "", commit: "", url: "" },
          update_available: false,
          comparable: true,
        },
        update: { can_update: false, blocked_reason: "no_update", active_job: null, last_job: done },
      }),
      { current: { active: null, last: done } },
    );
    expect(await screen.findByRole("button", { name: "刷新页面" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "检查更新" })).toBeTruthy();
    // 关键：不是"让管理员自己找刷新按钮"，而是页面自己会载入新版本
    expect(screen.getByText(/页面即将自动刷新/)).toBeTruthy();
  });

  // 数据迁移型终态是"完成"，不是"失败"：容器已经是新版本，只是不能只回退镜像。
  it("数据迁移型终态显示为已完成，并给出刷新页面", async () => {
    const now = new Date().toISOString();
    const done = job({
      id: 11,
      target_tag: "v2.1.0",
      status: "manual_required",
      failure_code: "data_epoch_changed",
      message: "更新已完成，但期间执行了数据迁移",
      requested_at: now,
      started_at: now,
      finished_at: now,
    });
    renderDialog(
      base({
        update: { can_update: false, blocked_reason: "no_update", active_job: null, last_job: done },
      }),
      { current: { active: null, last: done } },
    );
    expect(await screen.findByText("已完成")).toBeTruthy();
    expect(screen.getByRole("button", { name: "刷新页面" })).toBeTruthy();
    // 不能再出现红色失败块
    expect(document.querySelector(".rel-err")).toBeNull();
  });

  it("构建中显示阶段与进度，且不显示更新按钮", async () => {
    const running = job({
      id: 3,
      status: "building",
      step: "build",
      progress: 35,
      message: "构建镜像",
      finished_at: undefined,
    });
    renderDialog(
      base({
        update: {
          can_update: false,
          blocked_reason: "already_running",
          active_job: running,
          last_job: null,
        },
      }),
      { current: { active: running, last: null } },
    );
    expect(await screen.findByText("下载")).toBeTruthy();
    expect(screen.getByText("35%")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "立即更新" })).toBeNull();
  });

  // 核心回归：`??` 会把服务端明确的 active:null 当成"没数据"，
  // 回落到快照里的 queued 任务 —— 进度 0%、状态"排队中"、还给出一个点了必 409 的取消按钮。
  it("current 明确没有进行中时，不得回落到 info 里的过期任务", async () => {
    const stale = job({ id: 4, status: "queued", step: "queued", progress: 0, message: "已提交，等待更新程序领取" });
    renderDialog(
      base({
        update: {
          can_update: false,
          blocked_reason: "already_running",
          active_job: stale,
          last_job: null,
        },
      }),
      { current: { active: null, last: job({ id: 5, status: "success" }) } },
    );
    expect(await screen.findByText("已完成")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "取消更新" })).toBeNull();
    expect(screen.queryByText("0%")).toBeNull();
    // 过期快照里的 already_running 也不该再写给用户看
    expect(screen.queryByText(/已有更新正在进行中/)).toBeNull();
  });

  it("切换容器期间（502）保留最后进度并显示服务正在重启", async () => {
    const running = job({
      id: 6,
      status: "switching",
      step: "switch",
      progress: 75,
      message: "切换容器",
      finished_at: undefined,
    });
    const { fetchMock } = renderDialog(
      base({
        update: { can_update: false, blocked_reason: "already_running", active_job: running, last_job: null },
      }),
      { current: { active: running, last: null }, currentFailsFrom: 2 },
    );
    expect(await screen.findByText("75%")).toBeTruthy();
    // 手动触发第二次请求：模拟轮询撞上容器重建
    await client!.refetchQueries({ queryKey: ["admin", "system", "release", "current"] });
    expect(await screen.findByText(/服务重启中/)).toBeTruthy();
    // 进度不被清空
    expect(screen.getByText("75%")).toBeTruthy();
    expect(fetchMock).toHaveBeenCalled();
  });

  it("任务到终态后会重新取一次版本快照", async () => {
    const done = job({ id: 7, status: "success" });
    const { fetchMock } = renderDialog(base({ update: { can_update: false, blocked_reason: "no_update", active_job: null, last_job: done } }), {
      current: { active: null, last: done },
    });
    expect(await screen.findByText("已完成")).toBeTruthy();
    const releaseCalls = () =>
      fetchMock.mock.calls.filter((c) => {
        const u = String(c[0]);
        return u.endsWith("/admin/system/release") || u.endsWith("/admin/system/release/");
      }).length;
    // 首次加载 1 次 + 终态后 invalidate 至少 1 次
    await vi.waitFor(() => expect(releaseCalls()).toBeGreaterThanOrEqual(2));
  });

  it("切换中断按危险档展示，而不是当成普通完成", async () => {
    const interrupted = job({
      id: 12,
      status: "manual_required",
      failure_code: "interrupted_during_switch",
      message: "切换期间失去联系",
    });
    renderDialog(
      base({
        update: { can_update: false, blocked_reason: "no_update", active_job: null, last_job: interrupted },
      }),
      { current: { active: null, last: interrupted } },
    );
    expect(await screen.findByText("更新中断")).toBeTruthy();
    expect(screen.getByText(/确认后台是否还能打开/)).toBeTruthy();
  });
});

describe("releasePollDelay", () => {
  const running = { active: job({ status: "switching" }), last: null, server_time: "" };
  const idle = { active: null, last: job(), server_time: "" };

  it("任务在跑时 2s 一问", () => {
    expect(releasePollDelay(running, "success")).toBe(2000);
  });

  it("首屏没拿到数据时继续问（切换容器期间 502 就属于这种）", () => {
    expect(releasePollDelay(undefined, "pending")).toBe(2000);
    expect(releasePollDelay(undefined, "error")).toBe(2000);
  });

  it("有旧数据但这次失败时继续问，直到恢复", () => {
    expect(releasePollDelay(idle, "error")).toBe(2000);
  });

  it("明确没有进行中且请求成功时停止", () => {
    expect(releasePollDelay(idle, "success")).toBe(false);
  });
});

describe("needReloadAfter", () => {
  it("完成时间晚于这份 JS 加载时间 ⇒ 需要刷新", () => {
    const t = Date.now();
    const j = job({ finished_at: new Date(t + 1000).toISOString() });
    expect(needReloadAfter(j, t)).toBe(true);
  });

  it("完成时间早于加载时间 ⇒ 已经是新界面，不必刷新", () => {
    const t = Date.now();
    const j = job({ finished_at: new Date(t - 1000).toISOString() });
    expect(needReloadAfter(j, t)).toBe(false);
  });

  it("失败与回滚不算完成，不给刷新按钮", () => {
    const t = Date.now();
    const at = new Date(t + 1000).toISOString();
    expect(needReloadAfter(job({ status: "failed", finished_at: at }), t)).toBe(false);
    expect(needReloadAfter(job({ status: "rolled_back", finished_at: at }), t)).toBe(false);
    expect(needReloadAfter(null, t)).toBe(false);
  });
});

describe("stageIndex / failedStageIndex", () => {
  it("按 step 定位阶段", () => {
    expect(stageIndex("build", 20)).toBe(2);
    expect(stageIndex("switch", 75)).toBe(4);
    expect(stageIndex("verify", 90)).toBe(5);
    expect(stageIndex("queued", 0)).toBe(0);
  });

  it("step 缺失时按 progress 回落", () => {
    expect(stageIndex("failed", 100)).toBe(5);
    expect(stageIndex("failed", 60)).toBe(2);
    expect(stageIndex("failed", 0)).toBe(0);
  });

  it("终态 step 被覆盖后，用 failure_code 反推失败位置", () => {
    expect(failedStageIndex("tag_not_found", 100)).toBe(0);
    expect(failedStageIndex("dirty_worktree", 100)).toBe(0);
    expect(failedStageIndex("preflight_failed", 100)).toBe(1);
    expect(failedStageIndex("build_failed", 100)).toBe(2);
    expect(failedStageIndex("backup_failed", 100)).toBe(3);
    expect(failedStageIndex("switch_failed", 100)).toBe(4);
    expect(failedStageIndex("verify_failed", 100)).toBe(5);
    // 未知码按进度回推，而不是永远指到最后一步
    expect(failedStageIndex("agent_lost", 60)).toBe(2);
  });
});

describe("cleanNote", () => {
  it("剥掉 commit 前缀，只留人能读的那句", () => {
    expect(cleanNote("fix(update): 更新入口移到站名右侧")).toBe("更新入口移到站名右侧");
    expect(cleanNote("feat: 支持多行说明")).toBe("支持多行说明");
    expect(cleanNote("chore: 升级依赖")).toBe("升级依赖");
  });

  it("没有前缀的说明原样保留", () => {
    expect(cleanNote("修好更新完成后进度归零")).toBe("修好更新完成后进度归零");
  });

  it("多行逐行清洗，空行丢弃", () => {
    expect(cleanNote("fix: 第一条\n\nfix: 第二条")).toBe("第一条\n第二条");
  });
});

describe("noteLinesOf", () => {
  it("拆分成交付给列表的条目，空清单返回空数组（不渲染空块）", () => {
    expect(noteLinesOf("")).toEqual([]);
    expect(noteLinesOf("  \n\n ")).toEqual([]);
    expect(noteLinesOf("fix(update): 甲\nfeat: 乙")).toEqual(["甲", "乙"]);
  });
});

describe("terminalView", () => {
  it("成功 / 迁移完成 / 切换中断 / 回滚成功 四档语义不同", () => {
    expect(terminalView(job({ status: "success" })).tone).toBe("success");
    const migrated = terminalView(job({ status: "manual_required", failure_code: "data_epoch_changed" }));
    expect(migrated.tone).toBe("success");
    expect(migrated.title).toBe("已完成");
    expect(terminalView(job({ status: "manual_required", failure_code: "interrupted_during_switch" })).tone).toBe("danger");
    expect(terminalView(job({ status: "rolled_back", rollback_result: "ok" })).tone).toBe("warning");
    expect(terminalView(job({ status: "rolled_back", rollback_result: "failed" })).tone).toBe("danger");
  });
});
