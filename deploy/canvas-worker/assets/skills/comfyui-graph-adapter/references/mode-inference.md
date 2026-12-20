# 模式推断

模式不是从类名读出来的，而是从角色 + 可选性推出来的。

## 基础规则

| 图里的角色 | 模式 |
|---|---|
| 有 `ref_image` 容量 > 0 | `multi_ref` |
| 有 `frame_first` 且有 `frame_last` | `first_last_frame` |
| 只有 `frame_first` | `image_to_video` |
| 没有任何必需媒体 | `text_only` |
| 有 `ref_audio` 且最终是图片类模式 | 写入该模式 `refAudios.max` |
| 有 `ref_video` | 忽略，不声明可提交槽 |

## required / optional / clearable

```ts
required = spec.required && !spec.hasDefault && !canClear
clearable =
  spec.isOptional === true &&
  (上游是 hub 文件名键 / 可选 loader 输入 / 模型可选输入)
```

- 只有 `clearable` 的帧才能声明 `optional`；
- 帧 optional 时，请求不提供该帧必须清空上游模板素材；
- 清不掉就仍按 required，避免悄悄复用模板图。

## 多模式

同一张图可以同时声明 `text_only / image_to_video / first_last_frame`，但必须同时满足：

- 所有存在的帧路径都 `clearable`；
- 没有必需媒体；
- `/object_info` 明确 optional（离线保持单模式）。

多模式只是「同一张图能承担哪些提交形态」，提交时仍按请求模式走；不要自动替用户绑定能力。
