# 示例：异步提交 + 轮询（视频）

目标协议（虚构但常见的形态）：

- 提交：`POST /v1/videos`，`Authorization: Bearer <key>`，体 `{model, prompt, duration, ratio, resolution}`，返回 `{taskId}`
- 轮询：`GET /v1/videos/{taskId}`，返回 `{state: 'queued'|'running'|'succeeded'|'failed', video_url}`
- 取消：`POST /v1/videos/{taskId}/cancel`，404 视为已结束

`family: 'custom'`：宿主只下发 `duration/aspect/resolution/audio` 四个标量，
模式判断用 `input.videoMode`，**不要**读 `resolved.scene`。

```js
/* 我的网关 · 视频：提交 → 轮询 → 取消。
   上游限制：单请求 8MB（参考图 base64 内联极易越线），任务保留 24 小时。 */

function fail(message, code = 'PROVIDER', phase = 'unknown') {
  const e = new Error(message)
  e.code = code
  e.phase = phase
  return e
}

/* 必须是纯字面量：无注释、无函数、无模板字符串、无展开运算符，且以行首 } 收尾 */
export const meta = {
  id: 'mygw-video',
  version: '1.0.0',
  label: '我的网关 · 视频',
  capability: 'video',
  refs: 'url',
  ops: ['video.submit', 'video.poll', 'video.cancel'],
  hosts: ['cdn.mygw.example.com'],
  dialects: [
    {
      id: 'mygw-v1',
      label: 'MyGW v1',
      family: 'custom',
      ops: ['video.submit', 'video.poll', 'video.cancel'],
      traits: { shape: 'mygw-video' },
      encoding: {
        duration: { field: 'duration', form: 'number' },
        aspect: { field: 'ratio', form: 'ratio' },
        size: { field: 'resolution', form: 'tier' },
      },
    },
  ],
}

export default {
  ...meta,

  handlers: {
    video_submit: async (input, ctx) => {
      const r = ctx.resolved || {}
      const mode = input.videoMode || 'text_only'
      const images = (input.images || []).map(x => x.url || x.dataUri).filter(Boolean)

      if (mode === 'first_last_frame') {
        const last = input.lastImage && (input.lastImage.url || input.lastImage.dataUri)
        if (!images[0] || !last) throw fail('首尾帧需要首帧与尾帧', 'MODEL', 'connect')
      } else if (mode === 'image_to_video' && !images[0]) {
        throw fail('图生视频缺少首帧', 'MODEL', 'connect')
      }

      const body = {
        model: input.model,
        prompt: String(r.prompt || input.prompt || ''),
        duration: r.duration,
        ratio: r.aspect,
        resolution: r.resolution,
        ...(images[0] && mode !== 'text_only' ? { image: images[0] } : {}),
        ...(mode === 'first_last_frame' ? { last_image: input.lastImage.url || input.lastImage.dataUri } : {}),
      }

      /* 上游 8MB 上限：base64 参考图很容易越线，发之前拦下 */
      const bytes = new TextEncoder().encode(JSON.stringify(body)).length
      if (bytes > 8 * 1024 * 1024) {
        throw fail('请求体超过 8MB，请减少参考图或降低分辨率', 'MODEL', 'connect')
      }

      const res = await ctx.fetch(ctx.url('/v1/videos'), {
        method: 'POST',
        /* body 只接受 string / {base64,mime} / {multipart}：对象必须自己 JSON.stringify */
        headers: { ...ctx.config.headers, 'content-type': 'application/json' },
        body: JSON.stringify(body),
        timeoutMs: ctx.limits.timeoutMs,
      })
      if (!res.ok) {
        const text = await res.text().catch(() => '')
        const code = res.status === 401 || res.status === 403 ? 'AUTH'
          : res.status === 400 || res.status === 404 || res.status === 422 ? 'MODEL'
          : res.status === 402 ? 'QUOTA'
          : 'PROVIDER'
        throw fail('HTTP ' + res.status + ' ' + text.slice(0, 200), code, 'sent')
      }
      const json = await res.json()
      const taskId = json && (json.taskId || json.task_id || (json.data && json.data.id))
      if (typeof taskId !== 'string' || !taskId) throw fail('上游未返回 taskId', 'PROVIDER', 'sent')
      return { images: [], taskId }
    },

    video_poll: async (input, ctx) => {
      if (!input.taskId) throw fail('缺少 taskId', 'MODEL', 'connect')
      if (ctx.signal.aborted) throw fail('已取消', 'ABORTED', 'unknown')

      const res = await ctx.fetch(ctx.url('/v1/videos/' + encodeURIComponent(String(input.taskId))), {
        method: 'GET',
        headers: ctx.config.headers,
      })
      if (res.status === 404) return { images: [], status: 'failed' }
      if (!res.ok) throw fail('HTTP ' + res.status, 'PROVIDER', 'sent')

      const json = await res.json()
      const state = String((json && json.state) || '').toLowerCase()
      const url = json && (json.video_url || json.url)
      if (state === 'succeeded' && typeof url === 'string' && url) {
        return { images: [{ kind: 'url', url }], status: 'succeeded' }
      }
      if (state === 'failed') return { images: [], status: 'failed' }
      /* 未知状态也当进行中：拿不到状态就抛错会让一次网络抖动变成任务失败 */
      return { images: [], status: 'running' }
    },

    video_cancel: async (input, ctx) => {
      const res = await ctx.fetch(
        ctx.url('/v1/videos/' + encodeURIComponent(String(input.taskId || '')) + '/cancel'),
        { method: 'POST', headers: ctx.config.headers },
      )
      /* 取消要幂等：已结束的任务回 404/409 不算失败 */
      if (res.status === 404 || res.status === 409) return { images: [], status: 'cancelled' }
      if (!res.ok) throw fail('HTTP ' + res.status, 'PROVIDER', 'sent')
      return { images: [], status: 'cancelled' }
    },
  },
}
```

## 这份示例里值得照抄的点

| 点 | 为什么 |
|---|---|
| `meta` 里没有注释、没有模板字符串 | 目录装配用 `JSON.parse` 读它 |
| `encoding` 只写三个维度 | 上游没有音频开关，写了 `audio` 就是假声明 |
| 提交前算请求体字节 | 内联参考图越线时上游回 413，报文很难懂 |
| 404 轮询判 `failed` | 任务过期时不至于一直 `running` |
| 取消吞 404/409 | 用户连点两次不该报错 |
| 错误带 `code` + `phase` | 上层据此决定提示还是重试 |
