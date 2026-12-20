# 取消与 404 语义

## 症状

- 上游有取消接口，但返回 200 + body 里说“不可取消”；
- 已经完成的任务取消返回 404/409；
- 轮询 404 不知道是“未就绪”还是“已过期”。

## 取消

```js
async video_cancel(input, ctx) {
  if (!input.taskId) throw fail('taskId 为空', 'MODEL', 'connect')
  const res = await ctx.fetch(ctx.url('/videos/' + encodeURIComponent(input.taskId) + '/cancel'), {
    method: 'POST',
    headers: ctx.config.headers,
  })
  if (res.status === 404 || res.status === 409) return { images: [], status: 'cancelled' }
  if (res.ok) {
    const json = await res.json().catch(() => ({}))
    const code = json?.code
    if (code !== undefined && Number(code) !== 0 && Number(code) !== 200) {
      throw fail('上游拒绝取消：' + (json?.message || code), 'PROVIDER', 'sent')
    }
    return { images: [], status: 'cancelled' }
  }
  throw fail('取消失败 HTTP ' + res.status, 'PROVIDER', 'sent')
}
```

说明：只有 vidu / comfy 会真的发远端取消；多数厂商取消只是本地停止轮询，**不一定省钱**。

## 404 双义

| 时机 | 含义 | 处理 |
|---|---|---|
| 提交后 0–30s | 任务还在排队，查询端点未就绪 | `running` |
| 远超上游 TTL / 文档写“过期” | 任务不存在 | 抛 `PROVIDER`，消息含“任务不存在” |
| 提交阶段 404 | 路径写错 | `MODEL` + 原文 |

## 反例

1. `res.ok → cancelled`：200 + “can not cancel” 被当成功。
2. 所有 404 都 `failed`：排队期任务被判死。
3. 取消不判 `ctx.signal.aborted`：用户连点两次会打两次远端。
4. 声明 `video.cancel` 就以为能省钱：多数厂商不认。
