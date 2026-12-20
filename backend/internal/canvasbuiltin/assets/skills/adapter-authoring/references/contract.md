# 契约：包形状、ctx、input、返回

## 1. 文件与 meta

- 推荐：`export const meta = {...}` + `export default { ...meta, handlers }`（或 `...meta, invoke`）。`default` 必须带上 manifest 字段，只有 `{ handlers }` 会被运行期判为缺 id/version/label。
- 也接受：`export default { id, version, label, capability, refs, ops, dialects, handlers/invoke }`，即顶层字段直接写在 default 对象上。
- **不支持** `export default { meta: {...}, handlers }`（meta 不在顶层，静态/运行期都认不出 id）。
- `meta` 会被正则截取后 `JSON.parse`：
  - 不能有注释、函数、模板串、展开、外部变量；
  - 结束的 `}` 必须在**行首**；
  - 解析器会把**所有单引号替换成双引号** —— 字符串里不要出现撇号（`it's` 会坏）。
- `meta` 字段：

| 字段 | 必填 | 说明 |
|---|---|---|
| `id` | 是 | `^[a-z][a-z0-9-]{1,31}$`，必须等于文件名 |
| `version` | 是 | 语义化版本 |
| `label` | 是 | 列表显示名 |
| `capability` | 是 | `image` 必须声明且与 `image.submit` 一致；`video` / `music` 由 `ops` 决定，声明时需与 ops 一致 |
| `refs` | 是 | `none` / `url` / `dataUri` / `multipart` / `any` |
| `refsByModel` | 否 | 按 modelId 前缀覆盖 refs，最长前缀优先 |
| `ops` | 否 | 必须等于 `dialects[].ops` 的并集 |
| `hosts` | 否 | 额外允许的域名（**精确 host**，不支持 `*.` 与端口） |
| `dialects` | 是（新适配器） | 至少一个；每个含 `id`、`family`、`ops`、`encoding?`、`traits?`、`delegate?`、`pathPrefix?`。没有方言的旧 v3 包可继续执行已有模型，但不能新建模型 |

能力判定（与校验器一致）：**含 `image.submit` ⇒ `capability` 必须是 `'image'`；不含 ⇒ 不得声明 `'image'`。**
`refs` 决定参考图通道，缺省写 `any` 最安全。

方言字段说明：

- `family`：`custom` 走通用路径；`kling`/`vidu`/`seedance`/`autodl_minimax_h3`/`suno`/`grsai` 有内置解析器（新包一般用 `custom`）。
- `delegate`：把执行交给另一个包（网关转售同一协议时用），值是被委托的 pluginId。
- `pathPrefix`：只通过 `ctx.config.pathPrefix` 下发，`ctx.url()` **不会**自动加；需要时自己拼。
- `traits`：会被宿主读取（如 `shape`、`klingProtocol`），不是纯备注；不确定就不要写。

## 2. `ctx`（运行时）

```js
ctx.config.baseUrl       // 已归一化（可能带 /v1）
ctx.config.apiKey        // 明文 key（可信本地代码）
ctx.config.headers       // 宿主算好的最终请求头（直接用，别自己拼 Bearer）
ctx.config.extraHeaders  // 用户额外配置的头（已合并进 headers）
ctx.config.pathPrefix    // 方言声明的前缀（可能为 undefined）
ctx.limits               // { timeoutMs, maxRequestBytes, maxResponseBytes }
ctx.signal               // AbortSignal；每个 await 后判 ctx.signal.aborted
ctx.requestId            // 本次调用 id（每次不同，不是 job 键）
ctx.url(path)            // 拼到 baseUrl；空 path 会抛错
ctx.fetch(url, init)     // 唯一网络入口；body 三形态见 wire-requests
ctx.log(level, message)
ctx.reportProgress(pct)  // 上限 99
ctx.resolved             // 仅 handlers 分支有；custom 只有 duration/aspect/resolution/audio
```

**不存在**：`ctx.config.modelId`、`ctx.config.path`。
`ctx.config.pollIntervalMs` 存在（调试/本地服务可调，默认由宿主决定）。

## 3. `input`（按 kind）

| 字段 | 适用 | 说明 |
|---|---|---|
| `model` | 全部 | 上游标识；提交类是 `wireId || modelId`，图片是 `modelId` |
| `prompt` | 视频/图片/歌词 | 用户提示词 |
| `count` | 图片 | 期望张数；**宿主不截断** |
| `aspect` / `size` / `tier` / `quality` / `seed` | 图片 | 按上游接受的名字自己映射 |
| `watermark` | 视频/图片 | 布尔 |
| `images[]` | 视频/图片 | 每项 `{index, url?, dataUri?}`；图片另有 `mime` |
| `lastImage` | 视频 | 尾帧，形状同 images（无 mime） |
| `audios[]` | 视频/音乐 | **只有 `url`**，没有内联 dataUri |
| `videoMode` | 视频 | `text_only` / `image_to_video` / `first_last_frame` / `reference_to_video` 等 |
| `taskId` | 轮询/取消 | 提交时你自己编码的字符串 |
| `requestId` | 全部 | **提交类 = job id（可作幂等键）**；轮询/取消 = 模型条目 id（不可作幂等键） |

**没有**参考视频字段；需要参考视频的模型接不了，直接告诉用户。

## 4. 返回形状

- `image_submit`：**顶层数组**，元素 `{kind:'url',url}` 或 `{kind:'base64',base64,mime}`。
- 其他 kind：对象
  ```js
  { images: [...], status: 'running' | 'succeeded' | 'failed' | 'cancelled',
    taskId, text, musicClips, message }
  ```
  - `images` 可为空数组；只要有 `status` 就算合法结论；
  - `status:'succeeded'` 必须有产物（images/musicClips/text/taskId 任一），否则宿主报“假成功”；
  - `status:'failed'` 带 `message`，宿主播成 `PROVIDER` 并保留原因；
  - `status:'cancelled'` 不计失败。
- 相对 URL、空 base64 会立刻报错（不再静默丢）。
- `musicClips[]`：`title`、`imageUrl`、`audioUrl`（**必填**）、`batchIndex`。

## 5. 校验能查出什么

`plugin.validate` 会做：静态扫描（带行号）、manifest 规则、**运行时 handler 覆盖**、目录规则（ops=方言并集）、装载。
查不出：字段名是否被上游接受、状态词是否正确、产物键在哪一层 —— 这些只能靠 recipe + 试跑。
