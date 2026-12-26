import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";

import { useReleaseWatch } from "@/lib/useReleaseWatch";
import type { ReleaseInfo } from "@/types";

/**
 * 发版后换 chunk。
 *
 * 守三件事：常驻 useReleaseWatch 在页面版本 ≠ 服务端版本时整页刷新一次；
 * 同版本不刷；dev 执行器（本地 vite dev）不自动刷，避免打断开发。
 */

const reloadPage = vi.hoisted(() => vi.fn());

vi.mock("@/lib/version", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/version")>();
  return { ...actual, APP_VERSION: "v3.4.6", reloadPage };
});

function envelope(data: unknown) {
  return new Response(JSON.stringify({ code: 0, message: "success", error_code: "", data }), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

function releaseInfo(version: string, executor: string): ReleaseInfo {
  return {
    current: { version, node: "n1", mode: "full", env: "prod" },
    phase: "idle",
    agent: { online: true, host: "prod-1", version: "2", executor },
    manifest: {
      configured: false,
      url: "",
      error_kind: "",
      update_available: false,
      comparable: true,
    },
    update: { can_update: false, blocked_reason: "", active_job: null, last_job: null },
    running_tasks: 0,
  } as unknown as ReleaseInfo;
}

function Probe() {
  const q = useReleaseWatch();
  return <div data-testid="version">{q.data?.current?.version ?? ""}</div>;
}

function renderProbe() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  render(
    <QueryClientProvider client={client}>
      <Probe />
    </QueryClientProvider>,
  );
}

afterEach(() => {
  cleanup();
  sessionStorage.clear();
  reloadPage.mockClear();
  vi.unstubAllGlobals();
});

describe("useReleaseWatch · 发版整页刷新", () => {
  it("页面版本与服务端版本不一致时刷新一次", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => envelope(releaseInfo("v3.4.7", "agent"))));
    renderProbe();

    await waitFor(() => expect(screen.getByTestId("version").textContent).toBe("v3.4.7"));
    expect(reloadPage).toHaveBeenCalledTimes(1);
  });

  it("同版本不刷新", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => envelope(releaseInfo("v3.4.6", "agent"))));
    renderProbe();

    await waitFor(() => expect(screen.getByTestId("version").textContent).toBe("v3.4.6"));
    expect(reloadPage).not.toHaveBeenCalled();
  });

  it("dev 执行器不自动刷新", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => envelope(releaseInfo("v3.4.7", "dev"))));
    renderProbe();

    await waitFor(() => expect(screen.getByTestId("version").textContent).toBe("v3.4.7"));
    expect(reloadPage).not.toHaveBeenCalled();
  });
});