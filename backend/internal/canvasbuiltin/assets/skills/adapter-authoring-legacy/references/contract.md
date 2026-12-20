# 插件契约（ABI 3）

一个插件是**一个 `.mjs` 文件**，导出两样东西。

```js
export const meta = {
  id: 'mygw',
  version: '1.0.0',
  label: '我的网关',
  capability: 'image',
  ops: ['video.submit', 'video.poll'],
  refs: 'none',
  dialects: [ /* ... */ ],
}

export default {
  ...meta,
  handlers: {
    video_submit: async (input, ctx) => { /* ... */ },
    video_poll: async (input, ctx) => { /* ... */ },
  },
}
```

## 1. `meta` 的硬约束

| 约束 | 不满足的后果 |
|---|---|
| **纯字面量**：无注释、无函数、无模板字符串、无展开运算符、无外部标识符 | 目录装配解析失败 ⇒ 插件在列表里消失 |
| 整段以**行首 `}`** 收尾（正则 `/\{[\s\S]*?\n\}/` 切片） | 同上 |
| 字符串用单引号或双引号都行，但**单引号字符串内不能再有单引号** | 解析器把 `'` 粗暴替换成 `"`，会切坏 |
| `id` 与文件名一致，`^[a-z][a-z0-9-]{1,31}$` | 安装被拒（`E_IMPORT` 之前就报 id 不符） |
| `version`、`label` 非空 | `PLUGIN_INVALID` |
| `ops` = 所有 `dialects[].ops` 的并集 | 门禁 `check-plugin-abi` 失败；运行时按 ops 分派会缺 handler |
| 含 `image.submit` 时必须 `capability:'image'` 且 `refs` 合法 | 装载期 `PLUGIN_INVALID` |

`capability` 是 v3 时代的**单值标记**，运行时按下面两条判（`validateManifest`）：

| 你的 ops | `capability` 要写 | 还要什么 |
|---|---|---|
| 含 `image.submit` | `'image'` | `refs` 必填（`none/url/dataUri/multipart/any`） |
| 不含 `image.submit` | 任意非 `'image'` 值，真实包用 `'video'` / `'music'` | `refs` 可省 |

两条错法都会在装载期报 `PLUGIN_INVALID`：**含 image.submit 却写 `'video'`**、
**纯视频包写 `'image'`**（等于声称了没实现的图片能力）。

`refs`：`'none' | 'url' | 'dataUri' | 'multipart' | 'any'`，声明你的方言吃哪种参考图通道。
`hosts`：额外允许访问的主机（OSS/CDN 二级域名）。宿主的白名单 = baseUrl host ∪ `hosts`。

## 2. `dialects[]` 的形状

```js
{
  id: 'mygw-v1',            // 全局唯一
  label: 'MyGW v1',         // 设置页显示的方言名
  family: 'custom',         // 决定宿主用哪套 resolved 解析器
  ops: ['video.submit', 'video.poll'],
  traits: { shape: 'mygw-video' },   // 上游硬事实（可选，纯备注性）
  encoding: { /* 见 encoding.md */ },
}
```

`family` 只有 6 个有专属解析器：`kling` / `vidu` / `seedance` / `autodl_minimax_h3` / `suno` / `grsai`。
第三方一律 `'custom'`，宿主只下发 `duration` / `aspect` / `resolution` / `audio` 四个标量。

## 3. handlers

- 键名 = **kind**，不是 op：`video.submit` → `handlers.video_submit`。完整对照见 `ops-handlers.md`。
- 签名 `async (input, ctx) => result`。
- 抛错：`const e = new Error(msg); e.code = 'AUTH'; e.phase = 'sent'; throw e`。
- 返回形状按 kind 不同，见 `ops-handlers.md`。

旧的 `invoke(input, ctx)` 单入口仍可用（v3 兼容），但**新包一律用 handlers**：
一个包要同时提供视频提交与轮询时，单入口无法表达「这一次是哪件事」。

## 4. `ctx`（宿主注入，唯一的外界能力）

| 字段 | 内容 |
|---|---|
| `ctx.config.baseUrl` | 归一后的基地址（不含尾斜杠） |
| `ctx.config.apiKey` | 明文密钥（本地可信代码） |
| `ctx.config.headers` | **宿主算好的最终请求头**，直接 `headers: ctx.config.headers` 即可 |
| `ctx.config.extraHeaders` | 用户额外配的头（已并进 headers，一般不用单独读） |
| ~~`ctx.config.modelId`~~ | **不存在**：模型标识用 `input.model`（图片是 `modelId`，视频看方言） |
| ~~`ctx.config.path`~~ | **不存在**：路径覆盖没有下发，别写；要前缀用方言里的 `pathPrefix` |
| `ctx.config.pathPrefix` | 网关转售时的路径前缀（如 `/api/video/kling`） |
| `ctx.config.pollIntervalMs` | 轮询间隔覆盖（调试用；缺省用你自己的值） |
| `ctx.limits.timeoutMs` / `maxRequestBytes` / `maxResponseBytes` | 宿主上限 |
| `ctx.signal` | `AbortSignal`，长轮询要判 `ctx.signal.aborted` |
| `ctx.resolved` | **宿主算好的落位结果**（见下） |
| `ctx.url(path)` | 拼到 baseUrl 上 |
| `ctx.fetch(url, init)` | 唯一允许的联网方式；`init.body` 可以是字符串、`{base64,mime}`、`{multipart:[...]}` |
| `ctx.log(level, msg)` / `ctx.reportProgress(pct, note)` | 日志与进度 |

### `ctx.resolved` 里有什么

| 键 | 何时有 | 含义 |
|---|---|---|
| `duration` | 视频提交 | 秒数（数字），已按能力域吸附 |
| `aspect` | 视频提交 | 画幅字面量（如 `'16:9'`），已按方言 `encoding.aspect.form` 转换 |
| `resolution` | 视频提交 | 分辨率字面量（如 `'1080p'` 或像素串），已按 `encoding.size.form` 转换 |
| `audio` | 视频提交 | `true/false`（是否生成音频） |
| `prompt` | 视频提交 | 最终提示词（可能被上层加工过） |
| `watermark` | 视频提交 | 布尔 |
| 其它（`scene`/`ratio`/`maxRefs`…） | 仅内置 family | 内置解析器额外给的东西；`custom` 方言**不要依赖** |

`custom` 方言拿不到 `scene`：模式判断请用 `input.videoMode`，不要假设有 `resolved.scene`。

## 5. `input` 里有什么

| 字段 | 说明 |
|---|---|
| `model` | 上游标识（`wireId` 优先） |
| `prompt` | 提示词（视频/图片/歌词） |
| `count` | 期望张数（图片） |
| `images` | 参考图数组，每项 `{index, url?, dataUri?, mime?}`（两条通道都给） |
| `lastImage` | 尾帧（首尾帧模式），同上形状 |
| `audios` | 参考音频数组（视频方言声明了 `refs.audioInline` 时才有意义） |
| `videoMode` | `text_only` / `image_to_video` / `first_last_frame` / `multi_ref` / `library_multi_ref` |
| `taskId` | 轮询/取消类操作的**入参**（不是返回值） |
| `requestId` | 同一 job 内稳定，可作幂等键 |
| `seed` / `watermark` / `aspect` / `tier` / `size` / `quality` | 图片类字段 |

## 6. 运行时限制（装不上或跑不起来的最常见原因）

- 单文件、≤2MB（与编辑器、导入同一上限）；安装期静态扫描（`scan.ts`）会拒：`import`/`require`、`node:`、`process`、`Buffer`、
  `__dirname`、`eval`/`new Function`、`globalThis`/`WebAssembly`、裸 `fetch(`/`WebSocket`、
  TypeScript 语法（`interface`/`type X =`/`as const`/类型注解）、没有 `export default`。
- 允许：`export default`、`async/await`、顶级 `await`、`AbortController`、`TextEncoder/Decoder`、
  `atob/btoa`、`URL/URLSearchParams`、`setTimeout/setInterval`、`Math/JSON/Date`、`crypto.subtle`、
  `structuredClone`、`Promise.all`。
- 联网全走 `ctx.fetch`，宿主按 `baseUrl host ∪ meta.hosts` 逐跳校验重定向；超时/超限由宿主 kill。

## 7. 不要做的事

- 不要在包里读环境变量、写文件、起进程 —— 一律不可能，且扫描阶段就会被拒。
- 不要为「以后可能支持」加未使用的分支：每个 handler 都会被真实调用，死代码会被当成承诺。
- 不要把上游的 4xx 文本原样抛出当 message：映射到 `code`，把上游原文放进 message 尾部。
