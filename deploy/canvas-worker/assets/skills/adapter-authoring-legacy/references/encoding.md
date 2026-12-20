# encoding：字段落位（方言八维）

`encoding` 只回答「**放哪、什么形态**」，不回答「值是多少」。值由宿主算完放进 `ctx.resolved`。
你写 `encoding` 是为了让宿主知道把 `duration/aspect/resolution/...` 转换成什么字面量，
**不是**为了让包自己去发字段 —— 发字段仍在 handler 里，用 `ctx.resolved` 的值。

八维只有前四维对第三方方言有实际作用；后四维主要在图片方言用。

## 1. `duration`（视频最常用）

```js
duration: { field: 'duration', form: 'number' }   // 上游要 5
duration: { field: 'duration', form: 'string' }   // 上游要 "5"
```

宿主把秒数吸附到能力域（`capabilities.video.durations`）后放进 `resolved.duration`。
字段名必须是上游真实的名字（`duration` / `seconds` / `video_length` / `duration_sec`…）。

## 2. `aspect`（画幅）

```js
aspect: { field: 'ratio', form: 'ratio' }     // '16:9'
aspect: { field: 'size', form: 'pixel' }      // '1920x1080'（少见）
aspect: { form: 'prompt', template: '，画面比例 {aspect}' }  // 拼进提示词
aspect: { field: 'ratio', form: 'omit' }      // 不下发（图生视频由首帧定画幅）
```

`includeModes` / `omitModes` 可按模式收窄；不确定就别写，默认全模式下发。

## 3. `size`（分辨率）

```js
size: { field: 'resolution', form: 'tier' }    // '1080p'
size: { field: 'size', form: 'pixel' }         // '1920x1080'
```

`form:'tier_aspect_map'` + `valueMap`（键形如 `'720p|16:9'`）目前没有内置方言在用，
上游是「档位 × 画幅」查表时才可以考虑；查不到只能静默省略，所以优先让上游接受 tier 或 pixel。

## 4. `refs`（参考图通道）

```js
refs: { encoding: 'public_url' }        // 上游自己拉 URL
refs: { encoding: 'base64_data_uri' }   // 内联 data:image/png;base64,...
refs: { encoding: 'kling_base64' }      // 裸 base64（可灵系）
refs: { audioInline: true }             // 参考音频可内联
```

`refs` 与 `meta.refs` 是两件事：`meta.refs` 声明**这个包接受哪种通道**（宿主据此决定
往 `input.images` 里放 url 还是 dataUri），`dialects[].encoding.refs` 声明**这条方言怎么发**。
两者不一致时，以 `encoding.refs` 决定发法 —— 例如包整体吃 `dataUri`，但某条网关方言只能发公网 URL。

## 5. `count`（图片张数）

```js
count: { field: 'n', form: 'number', strategy: 'n' }   // 一个字段带数量
```

`strategy` 的 `sequential` / `parallel` 由上层拆任务，包内拿到的始终是单次请求。

## 6. `outputFormat`

```js
outputFormat: { field: 'response_format', value: 'png' }
```

## 7. `audio`（视频配音频开关）

```js
audio: { on: { generate_audio: true }, off: { generate_audio: false } }
```

只有 `on`/`off` 两套字面量；**发不发**由 `capabilities.video.audio` 在 DTO 里判定，
包里判断 `resolved.audio` 即可（`undefined` 表示上游没有这个能力，别硬发）。

## 8. `watermark`

```js
watermark: { field: 'watermark' }
```

## 写 encoding 的判据

1. 上游文档里**逐个字段**都能对上吗？对不上就说明这条方言还没看懂，先 `askUser`。
2. 值形态（数字/字符串/枚举/拼进提示词）与文档一致吗？
3. 同一个语义只声明一次：`duration` 声明了字段，就不要在 handler 里再塞一遍 `duration`。

## 反例（都真实发生过）

| 写法 | 问题 |
|---|---|
| `duration: { field: 'duration' }`（漏 `form`） | 宿主不知道发数字还是字符串，按缺省处理，可能与上游不符 |
| 包内自己把秒数乘 1000 再发 | 宿主已算好，重算就是第二真相 |
| `encoding.aspect.form='ratio'` 但 handler 自己拼 `'16:9'` 字符串 | 两边各写一份，改一处漏一处 |
| 声明 `refs.audioInline:true` 却把音频丢给公网 URL | 网关转售场景会 524，声明与行为不一致 |
