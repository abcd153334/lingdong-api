# 异步图片：submit → poll → 产物（包内完成）

## 症状

上游文档写“创建任务返回 taskId / 查询任务返回图片 URL”。图片链路**没有** `image.poll` 调用方，宿主只调一次 `image_submit`。

## 正例

```js
async image_submit(input, ctx) {
  const create = await ctx.fetch(ctx.url('/images/tasks'), {
    method: 'POST',
    headers: { ...ctx.config.headers, 'content-type': 'application/json' },
    body: JSON.stringify({ model: input.model, prompt: input.prompt }),
  })
  if (!create.ok) throw fail('提交失败 HTTP ' + create.status, 'PROVIDER', 'sent')

  const created = await create.json()
  const taskId = String(created?.data?.task_id || '')
  if (!taskId) throw fail('提交没有返回 task_id：' + JSON.stringify(created).slice(0, 200), 'PROVIDER', 'sent')

  const deadline = Date.now() + Math.min(ctx.limits.timeoutMs, 8 * 60_000)
  while (Date.now() < deadline) {
    if (ctx.signal.aborted) throw fail('已取消', 'ABORTED', 'sent')
    await new Promise(r => setTimeout(r, 3000))

    const res = await ctx.fetch(ctx.url('/images/tasks/' + encodeURIComponent(taskId)), {
      headers: ctx.config.headers,
    })
    if (res.status === 404) continue          // 可能只是未就绪
    if (!res.ok) throw fail('查询失败 HTTP ' + res.status, 'PROVIDER', 'sent')

    const json = await res.json()
    const state = String(json?.data?.status || '').toLowerCase()
    if (state === 'failed') throw fail('上游失败：' + (json?.data?.message || ''), 'PROVIDER', 'sent')
    if (state === 'succeeded' || state === 'success') {
      const urls = (json?.data?.images || []).map(x => x?.url).filter(Boolean)
      if (!urls.length) continue              // 状态成功但产物还没就绪
      return urls.map(url => ({ kind: 'url', url }))
    }
  }
  throw fail('轮询超时：' + taskId, 'TIMEOUT', 'sent')
}
```

## 反例

1. **声明 `image.poll` 并返回 `{ taskId }`**：`image_poll` 在 `UNROUTED_KINDS` 里，永远不会被调用 → 用户拿到空结果。
2. **在 `image_submit` 里写 `while(true)` 不判 `ctx.signal.aborted`**：取消后仍继续，直到 120s 被杀（图片外层预算更长，但插件会被 abort）。
3. **404 直接判 failed**：排队期上游常回 404，会把可恢复任务判死。
