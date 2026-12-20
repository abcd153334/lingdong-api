# 自检清单（提交前逐条过）

`plugin.validate` 会跑静态扫描 + manifest + 子进程装载，但它**不检查语义**：
字段名对不对、状态词认不认、返回形状合不合，它都发现不了。下面每条都是装配期查不出来的错。

## A. 文件与 meta

- [ ] 只有一个 `.mjs` 文件，没有 `import` / `require` / `node:` / `process` / `Buffer` / `globalThis` / `eval` / 裸 `fetch(`
- [ ] 有 `export const meta = {` 且整段以**行首** `}` 收尾
- [ ] `meta` 里没有注释、函数、模板字符串、展开运算符、外部标识符
- [ ] `meta.id` 与文件名一致，全小写、`^[a-z][a-z0-9-]{1,31}$`
- [ ] `meta.version` / `meta.label` 非空
- [ ] 含 `image.submit` ⇒ `capability:'image'` 且 `refs` 写了；不含 ⇒ `capability` **不是** `'image'`
- [ ] `export default { ...meta, handlers: {...} }`，与 `meta` 不矛盾

## B. 方言

- [ ] 每条方言有 `id` / `label` / `family` / `ops`
- [ ] 方言 `id` 全局唯一（不要与内置方言重名：`kling-v1`、`seedance-2-0` 之类已被占用）
- [ ] `meta.ops` = 所有方言 `ops` 的并集，不多不少
- [ ] `family` 是内置 6 个之一（确有对应协议）或 `'custom'`；`custom` 下不读 `resolved.scene`
- [ ] `encoding` 里出现过的字段名，都在上游文档里出现过

## C. handlers

- [ ] 每个 op 都有同名 handler（`video.submit` → `video_submit`）
- [ ] 没有多出来的 handler（声明了却没人调 = 假承诺）
- [ ] `video_submit` 返回 `{images: [], taskId}`，`taskId` 是非空字符串
- [ ] `video_poll` 三态覆盖：`running` / `succeeded`（带产物）/ `failed`
- [ ] `image_submit` 返回**数组**，不是 `{images:[...]}`
- [ ] `music_lyrics` 返回 `{images: [], text: '...'}`
- [ ] 轮询/取消里判了 `ctx.signal.aborted`

## D. 错误

- [ ] 每个 `throw` 都带 `code` 与 `phase`
- [ ] 401/403 → `AUTH`；400/404/422 → `MODEL`；402 → `QUOTA`；5xx → `PROVIDER`
- [ ] 本地参数校验用 `phase:'connect'`，上游回错用 `'sent'`
- [ ] 没有 `catch {}` 把失败变成「成功但空产物」

## E. 上游事实

- [ ] `ctx.url()` 拼路径，没有自己拼 baseUrl、没有自己补 `/v1`
- [ ] 请求头直接用 `ctx.config.headers`
- [ ] 上游对请求体/图片大小的上限，在发出去之前拦住
- [ ] 状态词大小写与文档一致（有的上游回 `SUCCEEDED`，有的 `succeeded`）
- [ ] 产物 URL 的键名与文档一致（`video_url` / `output` / `data.url`…）

## F. 装好之后

- [ ] 提醒用户建模型条目（`model.upsert`），否则适配器装了也用不上
- [ ] 模型条目的 `adapterId` = 插件 id，`dialect` = 方言 id

## 常见「校验通过但跑不通」的原因

| 症状 | 原因 |
|---|---|
| 插件列表里没有它 | `meta` 不是纯字面量，静态解析失败 |
| 一调用就 `PLUGIN_INVALID` | ops 与 handlers 不一致，或 capability/refs 配错 |
| 报「插件未返回任何产物」 | `video_submit` 没返回 `taskId`；或 `image_submit` 返回了对象而不是数组 |
| 轮询一直 running 到超时 | `video_poll` 识别不出成功状态，或产物键名取错 |
| 上游 401 | 用了自己的鉴权头而不是 `ctx.config.headers` |
| 上游 404 | 路径拼错（多/少 `/v1`），或没走 `ctx.url` |
| 大图请求失败 | base64 内联超过上游上限，且没有提前拦 |
