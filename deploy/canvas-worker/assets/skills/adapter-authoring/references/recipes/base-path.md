# 基址、路径与网关前缀

## 症状

- 路径 404，实际请求是 `/v1/v1/...`；
- 上游是 `/api/v3`、`/ent/v2`，不是 `/v1`；
- 网关要求统一前缀 `/api/video/kling`；
- 同一协议经不同网关转售。

## 规则

1. 厂商「地址形态」决定 base 是否已带 `/v1`（助手新建默认 `openai_v1`）。
2. 路径只写资源段：
   ```js
   ctx.url('/videos')            // openai_v1 → https://host/v1/videos
   ```
3. 只有 origin 模式才写 `/v1`：
   ```js
   ctx.url('/v1/videos')         // origin → https://host/v1/videos
   ```
4. 前缀用方言声明，包内自己拼：
   ```js
   const prefix = ctx.config.pathPrefix ?? ''   // '/api/video/kling'
   ctx.url(`${prefix}/videos`)
   ```
5. 同协议换壳用 `delegate`：
   ```js
   dialects: [{ id: 'relay', family: 'kling', ops: [...], delegate: 'kling', pathPrefix: '/api/video/kling' }]
   ```

## 正例

```js
const prefix = ctx.config.pathPrefix ?? ''
const res = await ctx.fetch(ctx.url(`${prefix}/videos`), {
  method: 'POST',
  headers: { ...ctx.config.headers, 'content-type': 'application/json' },
  body: JSON.stringify({ prompt: input.prompt }),
})
```

## 反例

1. 默认 `openai_v1` 下写 `ctx.url('/v1/videos')` → `/v1/v1/videos`。
2. 把前缀硬编码在 handler 里 → 换网关要改代码；应放方言 `pathPrefix`。
3. 为转售网关复制整份协议 → 两份漂移；应用 `delegate`。
4. 忘了把 CDN 域名写进 `meta.hosts` → 下载 `NETWORK_DENIED`。
