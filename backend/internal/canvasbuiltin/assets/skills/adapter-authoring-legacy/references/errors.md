# 错误与重试

## 1. 抛错的形状

```js
function fail(message, code = 'PROVIDER', phase = 'unknown') {
  const e = new Error(message)
  e.code = code
  e.phase = phase
  return e
}
```

`code` 决定上层怎么处理：

| code | 语义 | 上层行为 |
|---|---|---|
| `AUTH` | 密钥无效/未授权（401/403） | 提示检查密钥，不重试 |
| `QUOTA` | 余额/配额不足（402/429 且有配额语义） | 提示充值，不重试 |
| `MODEL` | 模型名/参数不被接受（400/404/422） | 提示改模型或参数 |
| `PROVIDER` | 上游故障（5xx、返回结构不符） | 可重试 |
| `TIMEOUT` | 超时 | 可重试 |
| `ABORTED` | 用户取消（`ctx.signal.aborted`） | 不重试、不计失败 |
| `PLUGIN_THROW` | 你的代码抛了未分类异常 | 记日志，视为插件 bug |

`phase` 决定「能不能安全重试」：

| phase | 含义 | 重试风险 |
|---|---|---|
| `connect` | 请求还没发出去（参数校验失败、拼装前就抛） | 安全 |
| `sent` | 已发出且确定失败（上游明确回错） | 可能已扣费，谨慎 |
| `unknown` | 已发出但结果未知（超时、连接中断） | 可能重复下单，需幂等键 |

**规则**：本地校验失败一律 `connect`；收到上游错误响应一律 `sent`；`ctx.fetch` 抛网络异常用 `unknown`。

## 2. HTTP 状态映射

```js
if (!res.ok) {
  const text = await res.text().catch(() => '')
  const code =
    res.status === 401 || res.status === 403 ? 'AUTH'
    : res.status === 402 || res.status === 429 ? 'QUOTA'
    : res.status === 400 || res.status === 404 || res.status === 422 ? 'MODEL'
    : 'PROVIDER'
  throw fail(`HTTP ${res.status} ${text.slice(0, 200)}`, code, 'sent')
}
```

不要把 429 一律当 `QUOTA`：有的上游用 429 表示瞬时限流，回 `code:'PROVIDER'` 让上层重试更合适。
判断依据是响应体里有没有「余额/配额」字样。

## 3. 超时与取消

```js
const res = await ctx.fetch(ctx.url(path), {
  method: 'POST',
  headers: ctx.config.headers,
  body,
  timeoutMs: ctx.limits.timeoutMs,
})
if (ctx.signal.aborted) throw fail('已取消', 'ABORTED', 'unknown')
```

轮询里每轮开头判一次 `ctx.signal.aborted`：用户点「停止」后不该再发下一轮。

## 4. 结构不符

上游 200 但没有你要的字段，属于 `PROVIDER`（上游行为与文档不一致），不要 `MODEL`：

```js
const id = json && (json.id || json.task_id || json.data?.id)
if (typeof id !== 'string' || !id) throw fail('上游未返回任务 ID', 'PROVIDER', 'sent')
```

可选链 `?.` 允许（不是 TypeScript 语法）。`as` 断言不允许。

## 5. 不要在包里吞错

```js
// 错：用户看到"生成成功"但没产物
try { return await submit() } catch { return { images: [], taskId: '' } }
```

吞错的后果是上层拿到空 `taskId`，轮询打到 `/tasks/`，最终报一个与真实原因无关的错。
宁可抛，让工具卡展示真实原因。

## 6. 自检

- 每个 `throw` 都有 `code` 与 `phase` 吗？
- 401/403 → `AUTH`；400/404/422 → `MODEL`；5xx → `PROVIDER` 吗？
- 本地参数校验失败写成 `connect` 了吗？
- 轮询循环里判 `ctx.signal.aborted` 了吗？
- 有没有 `catch {}` 把错误变成「成功但空」？
