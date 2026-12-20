# 视频：提交 + 轮询状态机

## 症状

上游给 `task_id`，查询返回状态词（`submitted/processing/succeeded/failed/expired`、`"3"`、`code:"Success"`）。

## 正例

```js
function statusOf(json) {
  const raw = String(json?.data?.status ?? json?.status ?? '').toLowerCase()
  if (raw === 'success' || raw === 'succeeded' || raw === '3') return 'succeeded'
  if (raw === 'failed' || raw === 'error' || raw === 'violation') return 'failed'
  if (raw === 'cancelled' || raw === 'canceled') return 'cancelled'
  return 'running'   // 未知一律当进行中
}

async video_submit(input, ctx) {
  const res = await ctx.fetch(ctx.url('/videos'), {
    method: 'POST',
    headers: { ...ctx.config.headers, 'content-type': 'application/json' },
    body: JSON.stringify({
      model: input.model,
      prompt: input.prompt,
      ...(ctx.resolved.duration !== undefined ? { duration: Number(ctx.resolved.duration) } : {}),
      ...(ctx.resolved.aspect ? { ratio: ctx.resolved.aspect } : {}),
    }),
  })
  if (!res.ok) throw fail('提交失败 HTTP ' + res.status, 'PROVIDER', 'sent')
  const json = await res.json()
  const taskId = String(json?.data?.task_id || json?.task_id || '')
  if (!taskId) throw fail('没有 task_id', 'PROVIDER', 'sent')
  return { images: [], taskId }
}

async video_poll(input, ctx) {
  if (!input.taskId) throw fail('taskId 为空', 'MODEL', 'connect')
  const res = await ctx.fetch(ctx.url('/videos/' + encodeURIComponent(input.taskId)), {
    headers: ctx.config.headers,
  })
  if (res.status === 404) return { images: [], status: 'running' }   // 排队期
  if (!res.ok) throw fail('查询失败 HTTP ' + res.status, 'PROVIDER', 'sent')

  const json = await res.json()
  const status = statusOf(json)
  if (status === 'failed') {
    return { images: [], status: 'failed', message: String(json?.data?.message || '上游失败') }
  }
  if (status === 'cancelled') return { images: [], status: 'cancelled' }
  if (status !== 'succeeded') return { images: [], status: 'running' }

  const url = json?.data?.video_url || json?.data?.output?.url
  if (!url) return { images: [], status: 'running' }   // 成功但产物未就绪
  return { images: [{ kind: 'url', url }], status: 'succeeded' }
}
```

## 反例

1. **只判 `succeeded`，其余当 failed**：`submitted` 会被立刻判死。
2. **`status:'succeeded'` 不带 images**：宿主报“假成功”。
3. **404 一律 failed**：见 `errors.md` 的 404 双义。
