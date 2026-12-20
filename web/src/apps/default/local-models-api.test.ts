import { createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { installLocalModelPath, useInstallLocalModelMutation } from "./local-models-api";

/**
 * 安装请求的路径与下载路线参数。
 *
 * 异步安装的契约只有两条：端点路径要对（模型 id 走 encodeURIComponent），
 * `sourceId` 为空时**不带参数**（等于自动换源），选了路线才带。
 */
const fetchMock = vi.fn();

beforeEach(() => {
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
  // 每次调用都重新构造响应：Response 的请求体只能读一次，复用会让第二次调用解析失败。
  fetchMock.mockImplementation(async () =>
    new Response(JSON.stringify({ code: 0, message: "ok", data: { ok: true, started: true } }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    }),
  );
});

afterEach(() => {
  vi.unstubAllGlobals();
});

function wrapper(client: QueryClient) {
  return ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
}

async function install(payload: { modelId: string; sourceId?: string }): Promise<string> {
  // gcTime:0：不排 GC 定时器，否则 vitest 跑完会被挂起的计时器拖住不退。
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { gcTime: 0 } },
  });
  const { result } = renderHook(() => useInstallLocalModelMutation(7), {
    wrapper: wrapper(client),
  });
  await result.current.mutateAsync(payload);
  client.clear();
  return fetchMock.mock.calls.at(-1)?.[0] as string;
}

describe("安装请求", () => {
  it("路径按应用与模型 id 拼接，模型 id 走转义", () => {
    expect(installLocalModelPath(7, "ppOcrV5Rec")).toBe(
      "/admin/apps/7/local-models/ppOcrV5Rec/install",
    );
    expect(installLocalModelPath(7, "a b")).toBe("/admin/apps/7/local-models/a%20b/install");
  });

  it("选了下载路线才带 sourceId", async () => {
    const url = await install({ modelId: "ppOcrV5Rec", sourceId: "hfMirror" });
    expect(url).toContain("/api/admin/apps/7/local-models/ppOcrV5Rec/install?sourceId=hfMirror");
  });

  it("自动换源不带 sourceId（空串与未传等价）", async () => {
    expect(await install({ modelId: "ppOcrV5Rec", sourceId: "" })).not.toContain("sourceId");
    expect(await install({ modelId: "ppOcrV5Rec" })).not.toContain("sourceId");
  });
});
