# 示例：同步返回图片

目标协议（虚构但常见）：

- `POST /v1/images/generations`，体 `{model, prompt, n, size}`，返回 `{data:[{url}]}`
- 参考图走 `POST /v1/images/edits`，multipart：`image` 字段（多张用 `image[]`）、`prompt`、`n`

```js
function fail(message, code = 'PROVIDER', phase = 'unknown') {
  const e = new Error(message)
  e.code = code
  e.phase = phase
  return e
}

export const meta = {
  id: 'mygw-image',
  version: '1.0.0',
  label: '我的网关 · 图片',
  capability: 'image',
  refs: 'any',
  ops: ['image.submit'],
  dialects: [
    {
      id: 'mygw-image-v1',
      label: 'MyGW Image v1',
      family: 'custom',
      ops: ['image.submit'],
      encoding: {
        size: { field: 'size', form: 'pixel' },
        count: { field: 'n', form: 'number', strategy: 'n' },
        refs: { encoding: 'public_url', form: 'multipart', field: 'image' },
      },
    },
  ],
}

export default {
  ...meta,

  handlers: {
    image_submit: async (input, ctx) => {
      const base = {
        model: input.model,
        prompt: input.prompt,
        n: Math.max(1, Number(input.count) || 1),
        ...(input.size ? { size: input.size } : {}),
      }
      const refs = (input.images || []).filter(x => x.url || x.dataUri)

      /* 无参考图：JSON 提交；有参考图：multipart 编辑 */
      if (!refs.length) {
        const res = await ctx.fetch(ctx.url('/v1/images/generations'), {
          method: 'POST',
          headers: { ...ctx.config.headers, 'content-type': 'application/json' },
          /* body 只接受 string / {base64,mime} / {multipart}：对象必须自己 JSON.stringify */
          body: JSON.stringify(base),
          timeoutMs: ctx.limits.timeoutMs,
        })
        if (!res.ok) throw fail('HTTP ' + res.status, res.status === 401 ? 'AUTH' : 'PROVIDER', 'sent')
        return toArtifacts(await res.json())
      }

      const parts = [
        { name: 'model', value: base.model },
        { name: 'prompt', value: base.prompt },
        { name: 'n', value: String(base.n) },
      ]
      /* 上游多图字段名是 image[]，单图也接受数组形式 */
      for (const ref of refs) {
        if (ref.url) parts.push({ name: 'image[]', value: ref.url })
        else parts.push({ name: 'image[]', base64: stripDataUri(ref.dataUri), mime: ref.mime || 'image/png', filename: 'ref.png' })
      }

      const res = await ctx.fetch(ctx.url('/v1/images/edits'), {
        method: 'POST',
        headers: ctx.config.headers,
        body: { multipart: parts },
        timeoutMs: ctx.limits.timeoutMs,
      })
      if (!res.ok) throw fail('HTTP ' + res.status, res.status === 401 ? 'AUTH' : 'PROVIDER', 'sent')
      return toArtifacts(await res.json())
    },
  },
}

function stripDataUri(value) {
  const text = String(value || '')
  const comma = text.indexOf(',')
  return comma >= 0 ? text.slice(comma + 1) : text
}

function toArtifacts(json) {
  const rows = (json && (json.data || json.images)) || []
  const out = []
  for (const row of rows) {
    if (row && typeof row.url === 'string' && row.url) out.push({ kind: 'url', url: row.url })
    else if (row && typeof row.b64_json === 'string' && row.b64_json) out.push({ kind: 'base64', base64: row.b64_json, mime: 'image/png' })
  }
  if (!out.length) throw fail('上游未返回图片', 'PROVIDER', 'sent')
  return out
}
```

## 要点

| 点 | 为什么 |
|---|---|
| `capability:'image'` + `refs:'any'` | 含 `image.submit` 的包这两项必填，否则装载期 `PLUGIN_INVALID` |
| `refs:'any'` | 图片参考图两条通道（url / dataUri）都收，宿主据此准备好 `images[]` |
| `body.multipart` 而不是自己拼 boundary | `ctx.fetch` 负责编码；手拼 boundary 是常见错误来源 |
| `image[]` 作为字段名 | 多图必须数组语义；单图也接受数组，避免两套分支 |
| `toArtifacts` 抛错兜底 | 上游 200 但 `data:[]` 时不能返回空数组当成功 |
| 返回数组而不是对象 | `image_submit` 的返回就是产物数组，不是 `{images}` |
