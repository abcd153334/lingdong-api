# 最小可跑模板

拷过去改三处：`id`、`baseUrl` 相关路径、`image_submit` 里的请求体。改完先 `plugin.validate`。

```js
export const meta = {
  "id": "my-gateway",
  "version": "1.0.0",
  "label": "My Gateway",
  "capability": "image",
  "refs": "any",
  "ops": ["image.submit"],
  "dialects": [
    {
      "id": "custom",
      "family": "custom",
      "ops": ["image.submit"]
    }
  ]
}

const fail = (message, code, phase) =>
  Object.assign(new Error(message), { code, phase })

function toArtifacts(json) {
  const rows = Array.isArray(json?.data) ? json.data : []
  return rows
    .map(row => (typeof row?.url === 'string' ? row.url : ''))
    .filter(Boolean)
    .map(url => ({ kind: 'url', url }))
}

export default {
  ...meta,
  handlers: {
    async image_submit(input, ctx) {
      const body = {
        model: input.model,
        prompt: input.prompt,
        n: Math.max(1, Number(input.count) || 1),
        ...(input.size ? { size: input.size } : {}),
      }

      const res = await ctx.fetch(ctx.url('/images/generations'), {
        method: 'POST',
        headers: { ...ctx.config.headers, 'content-type': 'application/json' },
        body: JSON.stringify(body),
        timeoutMs: ctx.limits.timeoutMs,
      })

      if (!res.ok) {
        const text = await res.text().catch(() => '')
        const code = res.status === 401 || res.status === 403 ? 'AUTH' : 'PROVIDER'
        throw fail('HTTP ' + res.status + '：' + text.slice(0, 200), code, 'sent')
      }

      const json = await res.json()
      const images = toArtifacts(json)
      if (!images.length) {
        throw fail('上游没有返回图片：' + JSON.stringify(json).slice(0, 200), 'PROVIDER', 'sent')
      }
      return images
    },
  },
}
```

要点：

- `meta` 是纯字面量、结尾 `}` 在行首；
- `image_submit` 返回**数组**；
- `body` 必须 `JSON.stringify`；
- `ctx.url('/images/generations')` 只在 origin 模式下正确；默认 `openai_v1` 已带 `/v1`。
