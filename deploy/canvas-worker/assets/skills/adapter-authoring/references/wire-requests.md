# 请求：base、path、body、multipart、SSE

## 1. baseUrl 与 `/v1`

厂商设置里有一个「地址形态」：

| 形态 | 含义 | 举例 |
|---|---|---|
| `origin` | 只用 origin，路径自己写全 | `https://api.klingai.com` + `/v1/videos` |
| `openai_v1`（助手新建默认） | 宿主已补 `/v1` | `https://api.openai.com/v1` |
| `anthropic_v1` | 宿主已补 `/v1` | — |

规则：

- 路径**只写资源段**：`ctx.url('/videos')`；
- 只有当 base 是 `origin` 时，才写 `ctx.url('/v1/videos')`；
- `joinUrl` 会在「base 以 `/v1` 结尾、path 又以 `/v1/` 开头」时去重一次，但不要依赖它；
- 上游是 `/api/v3`、`/ent/v2` 这类前缀时，把前缀写进 path，或把 base 配成 origin。

**反例**：默认 `openai_v1` 下写 `ctx.url('/v1/videos')` → 修复前去重前是 `/v1/v1/videos`，404。

## 2. `pathPrefix`（网关转售）

- 只在方言里声明：`dialects[0].pathPrefix = '/api/video/kling'`；
- 宿主把它放进 `ctx.config.pathPrefix`，**不会**自动加进 `ctx.url()`；
- 用法：
  ```js
  const prefix = ctx.config.pathPrefix ?? ''
  ctx.url(`${prefix}/videos`)
  ```

## 3. `delegate`（协议复用）

同一套协议经不同网关转售时，不要复制整份协议：

```js
dialects: [{ id: 'relay-kling', family: 'kling', ops: [...], delegate: 'kling' }]
```

宿主会把执行交给 `kling` 包，本包只负责连接与方言声明。

## 4. body 三形态

| 形态 | 用法 | content-type |
|---|---|---|
| `string` | `JSON.stringify(payload)` 或表单字符串 | 自己设 `application/json` |
| 纯对象 | 宿主自动 `JSON.stringify` | 未设 `content-type` 时补 `application/json` |
| `{base64, mime}` | 二进制上传 | 自动设为 `mime` |
| `{multipart: [...]}` | 文件 + 文本字段 | 自动生成 boundary |

**纯对象会自动按 JSON 发送**；二进制必须显式用 `{base64,mime}`。

```js
ctx.fetch(ctx.url('/videos'), {
  method: 'POST',
  headers: { ...ctx.config.headers, 'content-type': 'application/json' },
  body: JSON.stringify({ model: input.model, prompt: input.prompt }),
})
```

## 5. multipart

```js
body: {
  multipart: [
    { name: 'prompt', value: input.prompt },
    { name: 'image[]', base64, mime: 'image/png', filename: 'a.png' },
  ],
}
```

- 字段名带 `[]` 就原样写；
- 不能把 URL 塞进文件字段：需要 URL 的字段用文本 `value`；
- 需要先上传换 `file_id`/`name` 的（ComfyUI 槽位），先发上传请求，再用返回的 name 作为文本字段。

## 6. 响应

- `res.ok` / `res.status` / `res.headers`（键名已小写）；
- `await res.text()`、`await res.json()`、`await res.arrayBuffer()`；
- 非 JSON（HTML 错误页、二进制）不要 `json()`，先看 `content-type` 或 `text()` 前 200 字；
- `text/event-stream` 会**整包**返回：可以按行切 `data:` 解析，但没有增量回调。

## 7. 状态码之外的错误

很多网关 200 里带 `code`：

```js
const json = await res.json()
const code = json.code ?? json.status_code
if (code !== 0 && code !== 200 && code !== 'Success') {
  throw fail(`上游 code=${code}：${json.message ?? ''}`, 'PROVIDER', 'sent')
}
```

先判信封，再读产物。
