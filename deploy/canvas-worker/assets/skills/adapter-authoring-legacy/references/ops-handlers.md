# ops ↔ handlers 对照

handler 的键名是 **kind**（下划线），`meta.ops` 里的是 **op**（点号）。两边必须一一对应。

| op（`meta.ops` / `dialects[].ops`） | handler 键 | kind 来源 | 典型用途 |
|---|---|---|---|
| `video.submit` | `video_submit` | `video_submit` | 提交视频任务，返回 taskId |
| `video.poll` | `video_poll` | `video_poll` | 查任务状态，成功时给产物 URL |
| `video.cancel` | `video_cancel` | `video_cancel` | 取消任务（可幂等吞错） |
| `image.submit` | `image_submit` | `image_submit` | 同步产出图片（URL 或 base64） |
| `music.submit` | `music_submit` | `music_submit` | 提交音乐任务，返回 taskId（或直接给片段） |
| `music.poll` | `music_poll` | `music_poll` | 查音乐任务状态 |
| `music.lyrics` | `music_lyrics` | `music_lyrics` | 只写歌词，一次调用返回文本 |
| `text.chat` | — | 不走插件桥 | 对话由内置 OpenAI 兼容实现负责 |
| `audio.speech` | — | 不走插件桥 | 语音合成同上 |
| `models.list` | — | 不是 `GenerationOp` | 拉上游模型列表 |

**只有上表带 handler 的行会真正调用到你的包。** 把 `text.chat` 写进 ops 不会生效，
`plugin.validate` 的装载校验也不会替你发现「声明了但永远没人调」——
所以 `ops` 只写你确实实现了的。

## 各 kind 的入参与返回

### `video_submit`

入参：`model`、`prompt`、`images[]`、`lastImage?`、`audios[]`、`videoMode`、`requestId`、
`watermark`；标量在 `ctx.resolved`（`duration`/`aspect`/`resolution`/`audio`/`prompt`/`watermark`）。

返回：

```js
return { images: [], taskId: 'task-123' }
```

`taskId` 必须是非空字符串。拿不到就 `throw`（`code:'PROVIDER'`，`phase:'sent'`）。

### `video_poll`

入参：`taskId`、`model`。

返回三态之一：

```js
return { images: [], status: 'running' }
return { images: [{ kind: 'url', url }], status: 'succeeded' }
return { images: [], status: 'failed' }
```

`cancelled` 与 `failed` 必须分开：取消是用户意图，计成功率的逻辑会把 `failed` 记成失败。
拿不到状态就抛错，不要返回 `running` —— 那会让宿主一直轮询到超时。

### `video_cancel`

入参：`taskId`。取消要**幂等**：上游回 404/409 视为已结束，`return { images: [], status: 'cancelled' }`。

### `image_submit`

入参：`model`、`prompt`、`images[]`、`count`、`size`/`quality`/`aspect`/`tier`（可选）。

返回：

```js
return [{ kind: 'url', url }]                       // 上游给地址
return [{ kind: 'base64', base64, mime: 'image/png' }]  // 上游给字节
```

多张就返回多项；**宿主不按 `count` 截断**（多图拆分由上层策略处理）。

### `music_submit` / `music_poll`

与视频同形。音乐如有结构化交付物（标题/封面/批次），放 `musicClips`：

```js
return { images: [], taskId, musicClips: [{ title, imageUrl, audioUrl, batchIndex }] }
```

### `music_lyrics`

入参：`prompt`。返回文本：

```js
return { images: [], text: '歌词正文' }
```

## 常见错法

| 错法 | 症状 |
|---|---|
| handler 写 `'video.submit'` 当键名 | `plugin.validate` 报「ops 与 handler 不一致」；调用时找不到函数 |
| ops 声明 `video.poll` 但没写 `video_poll` | 提交成功、轮询时 `PLUGIN_INVALID` |
| 轮询永远返回 `running` | 宿主等满超时，用户看到「生成超时」 |
| 把 `failed` 也当 `succeeded` 返回 | 产物为空，上层存一条坏记录 |
| 用 `input.taskId` 之外的名字收任务号 | 轮询拿到 `undefined`，请求打到 `/tasks/undefined` |
