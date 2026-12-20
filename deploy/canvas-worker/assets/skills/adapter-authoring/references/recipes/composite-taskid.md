# 复合 taskId 与多产物

## 症状

- 一次提交返回**多个** task_id（每条一首歌/一个变体）；
- 任务号需要带上端点、模型或变体数才能查；
- 产物要按 `batchIndex` 配对。

## 规则

`taskId` 只是一个字符串，跨进程只靠它。把额外信息**编码进去**，轮询时解回来。

## 正例

```js
async music_submit(input, ctx) {
  const res = await ctx.fetch(ctx.url('/music/generate'), {
    method: 'POST',
    headers: { ...ctx.config.headers, 'content-type': 'application/json' },
    body: JSON.stringify({ prompt: input.prompt, n: 2 }),
  })
  const json = await res.json()
  const ids = (json?.data || []).map(x => String(x?.task_id || '')).filter(Boolean)
  if (!ids.length) throw fail('没有 task_id', 'PROVIDER', 'sent')
  // 变体数 | 各 id（id 里的 | 先编码）
  return { images: [], taskId: `suno:${ids.length}:${ids.map(encodeURIComponent).join('|')}` }
}

function parseTaskId(taskId) {
  const [kind, count, rest] = String(taskId).split(':')
  const ids = String(rest || '').split('|').filter(Boolean).map(decodeURIComponent)
  return { kind, count: Number(count) || ids.length, ids }
}
```

轮询时对每个 id 查一次，**全部终态**才 `succeeded`；产物用 `batchIndex` 标记。

## 反例

1. `taskId = String(json.data)` → `"id1,id2"`，轮询 `/tasks/id1,id2` 必 404。
2. 只取第一个 id → 第二首永远不出，用户以为少交付。
3. 把整个对象塞进 taskId → `[object Object]`。
4. 用 `|` `:` 分隔但不 `encodeURIComponent` → id 自带分隔符时解析错位。
