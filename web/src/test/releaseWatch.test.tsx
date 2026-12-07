import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";

import { releaseAttention, useReleaseWatch } from "@/lib/useReleaseWatch";
import type { ReleaseInfo } from "@/types";

/**
 * 版本更新红点的发现链路。
 *
 * 守一件事：**页面加载就是一次检查动作**。侧栏不能等用户点开更新弹窗才知道有新版本；
 * 只要清单结论缺失/过期，useReleaseWatch 就必须自己触发 POST /check，并把结果写回
 * 共享缓存，让红点在同一帧内亮起。
 */

function envelope(data: unknown) {
  return new Response(JSON.stringify({ code: 0, message: "success", error_code: "", data }), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

/** 后端刚重启/缓存为空：清单尚未检查。 */
const UNCHECKED = {
  current: { version: "v2.9.4", node: "n1", mode: "full" },
  phase: "unchecked",
  agent: { online: true, host: "prod-1", version: "2" },
  manifest: {
    configured: true,
    url: "https://example.com/release.json",
    error_kind: "",
    update_available: false,
    comparable: true,
  },
  update: { can_update: false, blocked_reason: "unchecked", active_job: null, last_job: null },
  running_tasks: 0,
} as unknown as ReleaseInfo;

/** 检查完成且发现新版本。 */
const AVAILABLE = {
  ...UNCHECKED,
  phase: "available",
  manifest: {
    ...(UNCHECKED as unknown as { manifest: Record<string, unknown> }).manifest,
    checked_at: new Date().toISOString(),
    latest: {
      version: "v2.9.5",
      tag: "v2.9.5",
      published_at: "2026-12-07",
      notes: "fix",
      commit: "",
      url: "",
    },
    update_available: true,
  },
  update: { can_update: true, blocked_reason: "", active_job: null, last_job: null },
} as unknown as ReleaseInfo;

/** 只消费 hook 的探针：红点为 1 表示 attention=true。 */
function Probe() {
  const q = useReleaseWatch();
  return <div data-testid="attention">{releaseAttention(q.data) ? "1" : "0"}</div>;
}

function renderProbe() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <Probe />
    </QueryClientProvider>,
  );
  return client;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("useReleaseWatch · 页面加载自动发现", () => {
  it("首次 GET 为 unchecked 时自动 POST /check，并点亮红点", async () => {
    // 与真实后端一致：检查成功后，后续 GET 应返回同一份新结论。
    let checked = false;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (url.includes("/admin/system/release/check") && method === "POST") {
        checked = true;
        return envelope(AVAILABLE);
      }
      return envelope(checked ? AVAILABLE : UNCHECKED);
    });
    vi.stubGlobal("fetch", fetchMock);

    renderProbe();

    // 不需要打开任何弹窗：GET 的 unchecked 会触发检查，检查成功即点亮。
    await waitFor(() =>
      expect(screen.getByTestId("attention").textContent, "红点未在自动检查后点亮").toBe("1"),
    );

    const posts = fetchMock.mock.calls.filter(([input, init]) => {
      const url = String(input);
      const method = ((init as RequestInit | undefined)?.method ?? "GET").toUpperCase();
      return url.includes("/admin/system/release/check") && method === "POST";
    });
    expect(posts.length, "页面加载没有触发 POST /check").toBeGreaterThan(0);
  });
});

describe("releaseAttention · 单一真相", () => {
  it("available/blocked 只认 manifest.update_available", () => {
    expect(releaseAttention({ phase: "available", manifest: { update_available: true } } as never)).toBe(true);
    expect(releaseAttention({ phase: "blocked", manifest: { update_available: true } } as never)).toBe(true);
    expect(releaseAttention({ phase: "blocked", manifest: { update_available: false } } as never)).toBe(false);
  });

  it("进行中的更新与空数据", () => {
    expect(releaseAttention({ phase: "preparing" } as never)).toBe(true);
    expect(releaseAttention({ phase: "ready" } as never)).toBe(true);
    expect(releaseAttention({ phase: "applying" } as never)).toBe(true);
    expect(releaseAttention(undefined)).toBe(false);
    expect(releaseAttention({ phase: "idle" } as never)).toBe(false);
  });
});
