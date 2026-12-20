# 错误：code、phase、HTTP 映射

## 1. 形状

```js
const fail = (message, code, phase) =>
  Object.assign(new Error(message), { code, phase })
```

`code`：`AUTH` / `QUOTA` / `MODEL` / `PROVIDER` / `TIMEOUT` / `ABORTED` / `PLUGIN_THROW`
`phase`：`connect`（未发出）/ `sent`（已发出）/ `unknown`

`phase` 决定上层是否敢重试：`connect` 可安全重试；`sent` 可能已计费。

## 2. HTTP → code（唯一口径）

| HTTP / 情况 | code | 备注 |
|---|---|---|
| 401 / 403 | `AUTH` | 头没带对，先查 `ctx.config.headers` |
| 402 | `QUOTA` | 余额/配额 |
| 429 | `QUOTA` 仅当响应体明确“余额/配额/积分不足”；否则 `PROVIDER` | 限流不等于配额 |
| 400 / 404（提交）/ 422 | `MODEL` | 参数/型号问题；422 若明确是审核则 `PROVIDER` 并保留原文 |
| 5xx | `PROVIDER` | |
| 响应不是 JSON / 结构不符 | `PROVIDER` | 附前 200 字原文 |
| 200 但信封 `code != 0/200/Success` | `PROVIDER` | 先判信封再取产物 |
| `ctx.signal.aborted` | `ABORTED` | 取消不是失败 |

## 3. 轮询 404 的双重含义

- 刚提交、任务还在排队 → 404 可能表示“未就绪” → **继续 running**；
- 任务已过期/被清理 → 404 表示“不存在” → 抛 `PROVIDER`，消息里带“任务不存在”，上层会决定是否重提。

判断依据：提交后经过的时间、上游文档是否写过 TTL、响应体是否有 code。**不要一刀切 `404 → failed`。**

## 4. 取消

- 204 / 200 空体 → 成功；
- 404 / 409 / “already finished” → 幂等成功；
- 200 + body `code` 说“不可取消” → 抛 `PROVIDER`（消息带原文），不要当系统故障重试；
- 只有 vidu / comfy 会真的发远端取消；其他厂商取消可能不省钱。

## 5. 禁止

```js
try { await ctx.fetch(...) } catch { return { images: [] } }   // 吞错 → 变“空产物”
```

必须保留 code/phase；不确定就 `PROVIDER` + `unknown`。
