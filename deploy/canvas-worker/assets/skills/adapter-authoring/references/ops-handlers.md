# op ↔ handler 与返回

## 1. 映射表

| op | handler 键 | 说明 |
|---|---|---|
| `image.submit` | `image_submit` | 同步出图，返回**数组**；异步图片也在里面自己轮询（见 recipe） |
| `video.submit` | `video_submit` | 返回 `{taskId}` |
| `video.poll` | `video_poll` | 返回 `running` / `succeeded` / `failed` / `cancelled` |
| `video.cancel` | `video_cancel` | 幂等：404/409 当成功 |
| `music.submit` | `music_submit` | 返回 `{taskId}` |
| `music.poll` | `music_poll` | 同上，成功后给 `musicClips` |
| `music.lyrics` | `music_lyrics` | 返回 `{text}` |
| `image.poll` | `image_poll` | **不会被调用**（`UNROUTED_KINDS`）；不要声明 |
| `text.chat` / `audio.speech` | — | 不走插件桥，写不出来 |

`invoke` 是合法兜底：只实现 `invoke` 时，所有 op 都进它，按 `kind` 自己分支。

## 2. 每个 handler 的入参

统一签名 `async (input, ctx) => ...`：

- `input`：见 `contract.md` §3；
- `ctx`：见 `contract.md` §2（handlers 分支才有 `ctx.resolved`）。

## 3. 关键：空产物规则

宿主把结果归一后这样判：

1. `images`（顶层数组，或对象里的 `images`）、`musicClips`、非空 `text`、非空 `taskId`、四个 `status` 任一个 → **合法**；
2. 全都没有 → `插件未返回任何产物`；
3. `status:'succeeded'` 但四类产物全空 → `声明 succeeded 但没有产物`（假成功）。

所以：

- 轮询未完成：`return { images: [], status: 'running' }`（不要返回空对象）；
- 成功：`{ images: [...], status: 'succeeded' }`；
- 失败：`{ images: [], status: 'failed', message: '上游原因' }`；
- 取消：`{ images: [], status: 'cancelled' }`。
- **未知状态一律按 `running`**（网络抖动不该判死）；只有明确失败才 `failed`。

## 4. `musicClips`

```js
return {
  images: [],
  status: 'succeeded',
  musicClips: clips.map((c, i) => ({
    title: c.title,
    imageUrl: c.cover,   // 不是 coverUrl
    audioUrl: c.audio,   // 必填
    batchIndex: i,
  })),
}
```

字段少了 `audioUrl`，落盘会失败。

## 5. 常见错法

| 错法 | 后果 |
|---|---|
| `image_submit` 返回 `{images:[...]}` | 顶层不是数组 → 宿主读不到产物 |
| 轮询成功只返回 `{status:'succeeded'}` | 假成功 → 报错 |
| 未知状态返回 `failed` | 一次 200 抖动就判死 |
| `video.poll` 不写 handler | 调用期 TypeError → `PLUGIN_THROW` |
| 在 `video_submit` 里自旋等结果 | 120s 被杀；轮询应交给宿主 |
| `taskId` 用对象/空串 | 轮询打到 `/tasks/[object Object]` |
