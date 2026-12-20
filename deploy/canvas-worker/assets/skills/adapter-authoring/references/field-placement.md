# 字段落位：哪些由宿主算、哪些要自己写

## 1. 分工

| 层 | 负责 |
|---|---|
| 宿主 | 把用户意图解析成**规范值**：时长秒数、画幅比例、分辨率、音频开关 |
| 插件 | 决定这些值**放到哪个字段**、用什么字面量（`768p` vs `2K`） |

`input` 里是原始意图，`ctx.resolved` 里是宿主算好的规范值。

## 2. `ctx.resolved`（仅 handlers）

`custom` 方言只有四个键：

```js
{ duration, aspect, resolution, audio }
```

- **没有** `prompt`、`watermark`、`size`、`count`；
- 提示词用 `input.prompt`，水印用 `input.watermark`；
- 值为 `undefined` 表示“用户没指定/不适用”，别发空字段。

## 3. `encoding` 的真实生效面

| 维度 | custom 方言 | 说明 |
|---|---|---|
| `refs.encoding` | **生效** | 决定参考图通道（public_url / data_uri / kling_base64） |
| `refs.audioInline` | 不生效 | `input.audios` 只有 url |
| `count.strategy` | **生效**（图片） | `n` = 一次请求多图；其余按并行任务拆 |
| `duration` | 仅内置 family 作开关 | custom 下不读；时长落位要自己写 |
| `aspect` | 不生效 | 自己映射 `input.aspect` |
| `size` | 不生效 | 分辨率来自 `input.size` / `capabilities`，不是 encoding |
| `outputFormat` | 不生效 | 自己决定 |
| `watermark` | 不生效 | 用 `input.watermark` 自己映射 |

结论：**custom 方言不要指望 encoding 帮你组装请求**。它主要表达“参考图怎么给”和“多图怎么拆”。

## 4. 常见映射

```js
// 时长：上游要数字
...(ctx.resolved.duration !== undefined ? { duration: Number(ctx.resolved.duration) } : {})

// 画幅：上游要 "16:9" / "portrait" / "480p竖"
const ratio = ctx.resolved.aspect            // '16:9'
const res = ctx.resolved.resolution          // '720p'

// 音频开关
...(ctx.resolved.audio !== undefined ? { generate_audio: ctx.resolved.audio } : {})

// 参考图：按通道选
const images = (input.images ?? []).map((img, i) => refs === 'dataUri' ? img.dataUri : img.url)
```

## 5. 反例

| 写法 | 后果 |
|---|---|
| `ctx.resolved.prompt` | undefined → 空提示词 |
| 依赖 `encoding.aspect.field` 自动落位 | 没有任何代码读它 → 上游用默认画幅 |
| 声明 `audioInline: true` 后读 `item.dataUri` | 永远 undefined → 静默丢音频 |
| 把 `input.count` 当“已截断” | 宿主不截断；多图要自己按上游能力限制 |
