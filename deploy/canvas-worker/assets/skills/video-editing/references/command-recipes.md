# 命令配方（剪辑台 Pro）

> 字段与参数范围以 `node:editorState({ include: ['catalog'] })` 与 `getNodeTools` 返回的 schema 为准；本文件只给组合顺序。

## 1. 新建轨道与添加片段

1. `getNodeTools` 确认 `editorApply` 参数。
2. `editorState` 读取 `media`（得到 `mediaId`、`durationMs`、`kind`）。
3. 需要新轨时先 `track.add`（type 取 `video | text | audio`），或直接用 `clip.add` 到已有兼容轨道。
4. 视频/音频片段必须带 `sourceDurationMs` ≥ `durationMs * speed`；图片无需源时长；文本片段需要 `text` 与可选 `style`。

```json
[
  { "type": "track.add", "track": { "id": "track-v2", "type": "video", "name": "补充画面", "muted": false, "hidden": false, "locked": false, "clips": [] } },
  { "type": "clip.add", "trackId": "track-v2", "strategy": "reject", "clip": { "type": "image", "id": "clip-cover", "name": "封面图", "startMs": 0, "durationMs": 3000, "mediaId": "media-1", "hidden": false, "locked": false, "effects": [], "filters": [], "keyframes": {} } }
]
```

## 2. 剪掉空白与重排

- 删除中间片段：`clip.delete { clipId, ripple: true }`，后续片段自动前移。
- 修剪入点/出点：`clip.trim { clipId, edge: 'start' | 'end', deltaMs | toMs, ripple }`。
- 批量移动：一次 `clip.move { moves: [{ clipId, trackId?, startMs }], ripple: false }`，先算好不相邻/不重叠的位置。
- 变速：`clip.setSpeed { clipId, speed }`（0.25–4），时长会按源区间自动重算，关键帧按比例缩放。

## 3. 转场

- 前提：同轨相邻且 `A.startMs + A.durationMs === B.startMs`。
- `transition.set { clipId: A.id, transition: { type: 'dissolve', durationMs: 600, params: {} } }`；清除传 `transition: null`。
- 常用类型：`dissolve`、`fade`、`flashWhite`、`flashBlack`、`slideLeft/Right/Up/Down`、`zoomIn/Out`、`blurDissolve`。

## 4. 特效、滤镜与关键帧

- 特效：`effect.add { clipId, effect: { type: 'blur' | 'sharpen' | 'glow' | 'vignette' | 'grain' | 'pixelate' | 'glitch', params } }`。
- 滤镜：`filter.add { clipId, filter: { type: 'adjust', params: { brightness, contrast, saturation, temperature, tint, exposure, fade, sharpen, vignette, grain } } }`。
- 关键帧：`keyframe.upsert { clipId, property, keyframe: { timeMs, value, interpolation } }`。
  - 数值属性：`transform.x/y/scale/rotation/opacity`、`audio.volume`、`effect.<type>.<param>`、`filter.<type>.<param>`。
  - 颜色属性：`text.color`（十六进制颜色）。
  - 插值：`linear | step | easeIn | easeOut | easeInOut | bezier`。
- 曲线：`keyframe.setCurve` 调整已有帧；`keyframe.remove` 删除。

## 5. 字幕与文本

- 文本片段：`clip.add` 到文本轨，或 `subtitle.import` 批量导入：
  `subtitle.import { cues: [{ startMs, endMs, text }], trackId?, style? }`。
- 导出会按文本轨生成 SRT；隐藏的文本片段不进入 SRT 与画面。
- 修改文本：`clip.update { clipId, patch: { text } }`；样式整体替换 `patch: { style }`。

## 6. 音频

- 音量/淡入淡出/静音：`clip.update { clipId, patch: { volume, fadeInMs, fadeOutMs, muted } }`。
- 视频原声开关：`clip.update { clipId, patch: { sourceAudioEnabled } }`。
- 混音由导出自动完成（多轨求和 + 限幅）；轨道静音用 `track.update { trackId, patch: { muted: true } }`。

## 7. 项目设置与封面

- 画幅/帧率：`project.setSettings { settings: { width, height, fps } }`（宽高为偶数 16–4096；fps 取 24/25/30/50/60）。
- 背景：`color` 或 `blur`。
- 封面：`frame`（时间点毫秒）或 `image`（图片素材 ID）；导出弹窗临时覆盖不会持久化。

## 8. 导出与等待

1. `editorExport { options: { width, height, fps, quality, range, coverOverride }, wait: true }`。
2. 若返回 `running: true`，用 `editorWait { jobId, seconds }` 接续；`seconds` 最大 20。
3. 完成后回报 `outputs.videoPath`、`outputs.coverPath`、`outputs.subtitlePath` 与 `editorMeta.exported`。
4. 导出参数校验失败或返回 `unsupported` 时，不要原样重试；根据 code 调整。

## 9. 撤销与重做

- `editorUndo { steps }` / `editorRedo { steps }`（1–20）；批量命令按整批撤销。
- 导出不会进入撤销历史；文档修改才会。
