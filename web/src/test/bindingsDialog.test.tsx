import { Profiler } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";

import { BindingsDialog } from "@/pages/admin/model-service/BindingsDialog";
import { ConfirmDialogHost } from "@/components/common/ConfirmDialog";
import type { ChannelItem, ModelBindingRow } from "@/types";

/**
 * 绑定面板数据链路（v3 覆盖层架构）回归 —— 对应方案 §9 验收标准。
 *
 * 旧架构的教训（v3 §2）：草稿/快照/版本三个本地副本靠 effect 与查询缓存对齐，
 * 引入渲染死循环（deps 含被写状态 + 无条件 setState），表现为"点击无效/勾选
 * 丢失"。覆盖层架构下这些缺陷在结构上不存在，这里的用例守三条防线：
 *   1. 交互确定性（A1/A2）：连点终态 = 最后一次点击语义，多勾选全部渲染；
 *   2. 缓存权威（A3/A4）：保存回写缓存后重开无额外 GET，refetch 自动 rebase；
 *   3. 死循环哨兵（A6）：渲染次数有界 —— 上一轮测试漏掉死循环的教训，必须机器化。
 */

function envelope(data: unknown, status = 200) {
  return new Response(JSON.stringify({ code: status === 200 ? 0 : status, message: "ok", error_code: "", data }), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function row(channel_id: number, over: Partial<ModelBindingRow> = {}): ModelBindingRow {
  return { channel_id, upstream_model: "", weight: 1, priority: 1, enabled: true, ...over };
}

function channel(id: number, name: string): ChannelItem {
  return {
    id,
    name,
    icon: "",
    icon_url: "",
    adapter_id: "openai",
    base_url: "https://example.test/v1",
    multi_key_mode: "polling" as ChannelItem["multi_key_mode"],
    groups: ["default"],
    weight: 1,
    priority: 1,
    rpm_limit: 0,
    max_concurrency: 0,
    inflight: 0,
    inflight_limit: 0,
    status: 1,
    auto_ban: false,
    balance_cny: null,
    key_count: 1,
    key_enabled_count: 1,
    switch_key_retry: false,
    version: 1,
    health: { fail_rate: 0, success_count: 0, fail_count: 0 } as ChannelItem["health"],
    adapter_config: {},
    bound_models: [],
  };
}

function bindingsPayload(version: number, bindings: ModelBindingRow[]) {
  return {
    model: { id: "gpt-x", enabled: true, modality: "text", endpoints: ["/v1/chat/completions"], version },
    bindings,
    fit: Object.fromEntries(
      [7, 9, 11, 12].map((id) => [
        String(id),
        {
          default_adapter_id: "openai",
          adapter_options: [{ id: "openai", label: "OpenAI 兼容", modality_ok: true, missing_endpoints: [] }],
          modality_ok: true,
          native_ok: false,
          openai_ok: true,
          missing_endpoints: [],
        },
      ]),
    ),
  };
}

const CH7 = channel(7, "主渠道");
const CH9 = channel(9, "备用渠道");
const CH11 = channel(11, "他人新增");
const CH12 = channel(12, "第三渠道");
const ALL = [CH7, CH9, CH11, CH12];

/** 可变 GET 结果 + PUT 响应的 fetch 桩。GET 结果用尽后停在最后一份。 */
function stubFetch(getResults: { version: number; bindings: ModelBindingRow[] }[], putReply?: () => Response) {
  const cursor = { i: 0 };
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url.includes("/bindings") && init?.method === "PUT") {
      return putReply ? putReply() : envelope({ version: 99, bindings: [], notes: [] });
    }
    if (url.includes("/bindings")) {
      const cur = getResults[Math.min(cursor.i, getResults.length - 1)];
      cursor.i++;
      return envelope(bindingsPayload(cur.version, cur.bindings));
    }
    throw new Error(`unhandled url: ${url}`);
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

function renderDialog(client: QueryClient, onRender?: () => void) {
  return render(
    <QueryClientProvider client={client}>
      <Profiler id="bind-dialog" onRender={onRender ?? (() => {})}>
        <BindingsDialog open modelId="gpt-x" channels={ALL} onClose={() => {}} />
      </Profiler>
      <ConfirmDialogHost />
    </QueryClientProvider>,
  );
}

function newClient(staleTime = 0) {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime, refetchOnWindowFocus: false } },
  });
}

function checkbox(id: number) {
  return screen.getByTestId(`bind-${id}`) as HTMLInputElement;
}

/** 行内的文本输入（上游模型名）。 */
function textInput(ch: number) {
  const rowEl = screen.getByTestId(`bind-${ch}`).closest(".ms-bind-row");
  if (!rowEl) throw new Error(`row ${ch} not rendered`);
  return rowEl.querySelector('input[type="text"]') as HTMLInputElement;
}

function getCount(fetchMock: ReturnType<typeof stubFetch>) {
  return fetchMock.mock.calls.filter(
    ([url, init]) => String(url).includes("/bindings") && init?.method !== "PUT",
  ).length;
}

function putBodies(fetchMock: ReturnType<typeof stubFetch>) {
  return fetchMock.mock.calls
    .filter(([, init]) => init?.method === "PUT")
    .map(([, init]) => JSON.parse(String(init?.body)) as { version: number; bindings: { channel_id: number }[] });
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("BindingsDialog · 覆盖层数据链路", () => {
  /** A1（症状①）：同一复选框连点 5 次，终态 = 第 5 次点击语义，无吞点击。 */
  it("快速连点 5 次：终态为最后一次点击的结果", async () => {
    stubFetch([{ version: 1, bindings: [row(7)] }]);
    const client = newClient();
    renderDialog(client);
    await waitFor(() => expect(checkbox(7).checked).toBe(true));

    for (let i = 0; i < 5; i++) fireEvent.click(checkbox(9));

    // 奇数次 → 勾选；行内字段区同步渲染。
    expect(checkbox(9).checked).toBe(true);
    expect(textInput(9)).toBeTruthy();
    const save = screen.getByRole("button", { name: "保存" }) as HTMLButtonElement;
    expect(save.disabled).toBe(false);
  });

  /** A2（症状②）：依次勾选两个渠道，两行同时显示且勾选态正确。 */
  it("依次勾选两个渠道：两行都渲染且勾选态正确", async () => {
    stubFetch([{ version: 1, bindings: [row(7)] }]);
    const client = newClient();
    renderDialog(client);
    await waitFor(() => expect(checkbox(7).checked).toBe(true));

    fireEvent.click(checkbox(9));
    fireEvent.click(checkbox(12));

    expect(checkbox(9).checked).toBe(true);
    expect(checkbox(12).checked).toBe(true);
    expect(checkbox(7).checked).toBe(true);
    // 三个已勾选行都渲染了字段区（单容器内，无行丢失）。
    expect(textInput(9)).toBeTruthy();
    expect(textInput(12)).toBeTruthy();
    expect(textInput(7)).toBeTruthy();
  });

  /** A3（症状③根治）：保存回写缓存后重开，无额外 GET、显示新绑定。 */
  it("保存后立即重开：缓存已是响应值，无额外 GET 请求", async () => {
    const putReply = () => envelope({ version: 8, bindings: [row(9)], notes: [] });
    const fetchMock = stubFetch(
      [
        { version: 1, bindings: [row(7)] },
        { version: 8, bindings: [row(9)] },
      ],
      putReply,
    );
    // 30s staleTime：复现"保存后 30s 内重开"的窗口；回写命中则不发 GET。
    const client = newClient(30_000);
    const { unmount } = renderDialog(client);
    await waitFor(() => expect(checkbox(7).checked).toBe(true));

    fireEvent.click(checkbox(7));
    fireEvent.click(checkbox(9));
    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(putBodies(fetchMock).length).toBe(1));

    const getsAfterSave = getCount(fetchMock);
    unmount();
    renderDialog(client);

    // 缓存已被 PUT 响应 setQueryData 权威更新：重开直接渲染新绑定，零 GET。
    await waitFor(() => expect(checkbox(9).checked).toBe(true));
    expect(checkbox(7).checked).toBe(false);
    expect(getCount(fetchMock)).toBe(getsAfterSave);
    // CAS 版本随缓存更新：保存版本号来自响应的 8。
    expect(client.getQueryData(["admin", "model-bindings", "gpt-x"])).toMatchObject({
      model: { version: 8 },
    });
  });

  /** A4：编辑中 refetch 落地 → edits 保留、rebase 正确；"还原为服务端原值"用例。 */
  it("编辑中查询刷新：覆盖层保留并 rebase；移除后重新勾选还原为服务端原值", async () => {
    const fetchMock = stubFetch([
      { version: 1, bindings: [row(7, { upstream_model: "srv-7" })] },
      { version: 2, bindings: [row(7, { upstream_model: "srv-7" })] },
    ]);
    const client = newClient();
    renderDialog(client);
    await waitFor(() => expect(checkbox(7).checked).toBe(true));

    // 未保存操作：勾上备用渠道并改它的上游名。
    fireEvent.click(checkbox(9));
    fireEvent.change(textInput(9), { target: { value: "custom-9" } });
    expect(textInput(9).value).toBe("custom-9");

    // 编辑中查询刷新（等价一次 invalidate 后的 refetch）。
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["admin", "model-bindings"] });
    });

    // rebase：覆盖层原样保留（9 勾选 + custom-9），7 仍按服务端值勾选。
    expect(checkbox(9).checked).toBe(true);
    expect(textInput(9).value).toBe("custom-9");
    expect(checkbox(7).checked).toBe(true);
    expect(textInput(7).value).toBe("srv-7");

    // 移除 7 再重新勾选：还原为服务端原值（不是新增默认值空串）。
    fireEvent.click(checkbox(7));
    expect(screen.queryByTestId("bind-7")?.closest(".ms-bind-row")?.querySelector('input[type="text"]')).toBeNull();
    fireEvent.click(checkbox(7));
    expect(checkbox(7).checked).toBe(true);
    expect(textInput(7).value).toBe("srv-7");
  });

  /** A5：409 全链路 —— 横幅、改动保留、rebase、二次保存成功。 */
  it("409 冲突：横幅 + 改动保留 + rebase 到服务端最新 + 二次保存成功", async () => {
    let putCalls = 0;
    const fetchMock = stubFetch(
      [
        { version: 1, bindings: [row(7)] },
        { version: 5, bindings: [row(7), row(11)] },
      ],
      () => {
        putCalls++;
        if (putCalls === 1) {
          return new Response(
            JSON.stringify({ code: 409, message: "模型已被他人修改", error_code: "model_conflict", data: null }),
            { status: 409, headers: { "Content-Type": "application/json" } },
          );
        }
        return envelope({ version: 9, bindings: [row(7), row(9), row(11)], notes: [] });
      },
    );
    const client = newClient();
    renderDialog(client);
    await waitFor(() => expect(checkbox(7).checked).toBe(true));

    fireEvent.click(checkbox(9)); // 我的未保存改动
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    // 横幅出现；改动保留；他人新增的渠道 11 经 rebase 显示为已勾选。
    expect(await screen.findByText("模型已被他人修改，已刷新最新绑定")).toBeTruthy();
    expect(checkbox(9).checked).toBe(true);
    expect(checkbox(11).checked).toBe(true);

    // 二次保存：CAS 用 refetch 后的版本 5。
    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(putBodies(fetchMock).length).toBe(2));
    const bodies = putBodies(fetchMock);
    expect(bodies[1].version).toBe(5);
    expect(bodies[1].bindings.map((b) => b.channel_id).sort((a, b) => a - b)).toEqual([7, 9, 11]);

    // 保存成功：横幅消失，缓存为响应值。
    await waitFor(() => expect(screen.queryByText("模型已被他人修改，已刷新最新绑定")).toBeNull());
    await waitFor(() =>
      expect(client.getQueryData(["admin", "model-bindings", "gpt-x"])).toMatchObject({
        model: { version: 9 },
      }),
    );
    expect(checkbox(9).checked).toBe(true);
  });

  /** A7：在售模型清空全部绑定需确认；确认后提交空集合，缓存同步停用。 */
  it("清空全部绑定：确认后提交空集合并同步停用模型；取消则不发 PUT", async () => {
    const fetchMock = stubFetch(
      [{ version: 1, bindings: [row(7)] }],
      () => envelope({ version: 2, bindings: [], notes: [], auto_disabled: true }),
    );
    const client = newClient();
    renderDialog(client);
    await waitFor(() => expect(checkbox(7).checked).toBe(true));

    fireEvent.click(checkbox(7));
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    const confirm = await screen.findByRole("dialog", { name: "清空全部绑定" });
    expect(confirm.textContent).toContain("自动停用模型");
    // 取消：不提交，改动保留
    fireEvent.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "清空全部绑定" })).toBeNull(),
    );
    expect(putBodies(fetchMock).length).toBe(0);
    expect(checkbox(7).checked).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "保存" }));
    await screen.findByRole("dialog", { name: "清空全部绑定" });
    fireEvent.click(screen.getByRole("button", { name: "清空并停用" }));

    await waitFor(() => expect(putBodies(fetchMock).length).toBe(1));
    expect(putBodies(fetchMock)[0].bindings).toEqual([]);
    await waitFor(() =>
      expect(client.getQueryData(["admin", "model-bindings", "gpt-x"])).toMatchObject({
        model: { version: 2, enabled: false },
      }),
    );
  });

  /** A6（死循环回归哨兵）：静置期渲染次数有界 —— 上一轮死循环的机器化防线。 */
  it("静置 150ms 内渲染次数有界（无对齐 effect 死循环）", async () => {
    stubFetch([{ version: 1, bindings: [row(7)] }]);
    const client = newClient();
    const renders = { n: 0 };
    renderDialog(client, () => {
      renders.n++;
    });
    await waitFor(() => expect(checkbox(7).checked).toBe(true));

    const baseline = renders.n;
    await new Promise((r) => setTimeout(r, 150));
    // 旧缺陷：deps 含被写状态 + 无条件 setState → 渲染永不停止（150ms 内成百上千次）。
    expect(renders.n - baseline).toBeLessThan(10);
  });
});
