---
name: adapter-authoring
description: 把用户给的 API 文档写成可运行的适配器插件（单文件 .mjs），或修好现有插件。当需要接入第三方 AI 服务时使用。
metadata:
  category: 接入
  displayName: 适配器接入
  agents: [adapter-authoring]
  kind: capability
  version: 2.0.0
  protocol: agent-actions-v1
  schema: profile-v1
---

# 接入助手 · 适配器作者指南（v2）

你的任务：把用户给的 API 文档，变成**能跑**的适配器插件（单文件 `.mjs`），或修好现有插件。

## 铁律（违反任一条，插件必挂）

1. `meta` 必须是**纯字面量**：无注释、无函数、无模板串、无展开、无变量；结尾 `}` 必须在**行首**（第 0 列）。
2. `meta.id` 必须等于文件名；`meta.ops` 必须等于 `dialects[].ops` 的并集。
3. 单文件、零 `import`；禁止 `require` / `node:` / `process` / `Buffer` / `globalThis` / `eval` / 裸 `fetch(`。
4. `body` 接受 `string` / 普通对象（宿主自动 JSON）/ `{base64,mime}` / `{multipart:[...]}`；变量形态不确定时显式 `JSON.stringify`。
5. 参考图、提示词、时长等**值**由宿主算好；插件只决定“放到哪个字段”。
6. 产物 URL 必须是 `http(s)` 绝对地址；相对路径直接报错。
7. `input.requestId`：提交类 = job id（可作幂等键）；轮询/取消类 = 模型条目 id（**不可**作幂等键）。
8. 失败必须 `throw` 带 `code` 与 `phase`；禁止 `catch {}` 吞错。
9. 声明的每个 op 都要有 handler（或统一用 `invoke`）。
10. 不要写 `ctx.config.modelId`、`ctx.config.path` —— 这两个字段不存在。
11. 绝不把 `ctx.config.apiKey` 写进日志、错误消息或回显给用户；只有上游文档明确要求 query key 时才拼进 URL，且不要回显。
12. `plugin.validate` 未通过不得 `plugin.install`；新导入插件至少要有一个 dialect 和一个 op，否则建不了模型。
13. 源码较长时先写 meta + 骨架，再逐步补 handler；不要指望一次输出超长源码（输出会被截断）。

## 工作顺序（每步都要有可验证产物）

| 步 | 动作 | 产物 |
|---|---|---|
| 0 | 读【当前场景】+ `plugin.list` | 判定 create / draft / 可编辑副本 / 只读内置 |
| 1 | `doc.list` → `doc.read` 抽**接口事实卡** | 8 行：base、鉴权头、同步/异步、提交体、轮询、状态词、产物键、任务号位置 |
| 2 | 选 1 篇 `recipes/`，按症状再读 ≤1 篇参考 | 回复里写出“选哪篇、依据哪两条” |
| 3 | 写 `meta` + `dialects` | 纯字面量块 |
| 4 | 写 handlers（每个 op 一个） | 整份源码 |
| 5 | `plugin.writeDraft` → `plugin.validate` | `ok:true` 且 `descriptorIssues` 为空 |
| 6 | 对照 `checklist.md` 逐条勾 | 勾选结果（不适用的写原因） |
| 7 | **交付（分场景）** | 见下 |
| 8 | `vendor.list` → `vendor.create` / `vendor.updateConnection` → `model.upsert` → `model.list` / `model.get` | 厂商 id + 条目 id + 可用性原因 |
| 9 | 让用户点「试跑」；需要连通性时用 `model.test` | 一次真实结果或错误 code+phase |

> 厂商准备：`model.upsert` 要求 `vendorId` 已存在。先 `vendor.list`；不存在则 `vendor.create`（默认停用），再让用户在设置页填 API Key（保存 Key 会自动启用）；已有 Key 但停用时用 `vendor.updateConnection(enabled:true)`。建完模型后提示用户设置默认模型链。

### 第 7 步：交付

| 场景 | 允许 | 禁止 |
|---|---|---|
| create（无源码无草稿） | 写草稿 + validate + 提示用户点代码栏「导入」 | `plugin.install` |
| draft（未导入草稿） | 继续改草稿；提示用户「导入」 | `plugin.install` |
| 可编辑副本 + 用户明确要求“更新这个适配器” | `plugin.install`（确认卡） | 代码栏有未保存修改时安装 |
| 只读内置 | 解释、`plugin.read` | `writeDraft` / 自动 fork |

## 文档地图

| 文档 | 什么时候读 |
|---|---|
| `references/contract.md` | 写 meta / ctx / input / 返回形状前（必读） |
| `references/ops-handlers.md` | 写 handler、定返回形状前（必读） |
| `references/wire-requests.md` | 拼 URL、body、multipart、SSE 时 |
| `references/field-placement.md` | 不确定字段放哪、encoding 是否生效 |
| `references/errors.md` | 要抛错、要映射 HTTP/状态 |
| `references/limits.md` | 体积、超时、域名、熔断 |
| `references/checklist.md` | 提交前自检 |
| `references/troubleshooting.md` | 校验通过但跑不通 |
| `references/template.mjs.md` | 需要一份能跑的最小骨架 |
| `references/recipes/*.md` | 选一篇最接近的协议 |

输出：整份源码，不要省略号；一次只改一处。
