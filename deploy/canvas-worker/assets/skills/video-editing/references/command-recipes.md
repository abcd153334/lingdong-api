# 命令配方（剪辑工作台2.0）

> 字段名、参数范围、枚举、限额与默认值以 `getNodeTools({ names: ['node:editorApply', ...] })` 返回的 schema 与 `editorState({ include: ['catalog'] })` 为准；本文件只给组合顺序与注意事项，示例字面量不是完整定义。
>
> 所有节点函数通过 `nodeTools({ nodeId, name: 'node:editor*', args: {...} })` 调用；`editorApply` 的 `commands` 最多 50 条，原子提交，失败整体回滚并返回 `index/code/message`。复杂批次可先 `dryRun: true` 预检。

## 1. 新建轨道与添加片段

1. `getNodeTools` 确认 `node:editorApply` 参数。
2. `editorState` 读取 `media`（得到 `mediaId`、`durationMs`、`kind`）。
3. 需要新轨时先 `track.add`（`type` 取 `video | image | text | audio`；`video` 轨接受视频与图片，`image` 轨只接受图片，`text`/`audio` 各自专用）。`track.add` 追加到数组末尾即最顶层；要调整层级用 `track.move { trackId, index }`。
4. `clip.add` 可放入已有兼容轨道，`strategy`：`reject` 重叠报错、`overwrite` 覆盖重叠片段、`append` 追加到该轨末尾。视频/音频片段必须带 `sourceDurationMs` 覆盖实际消耗的源区间（常量速度约 `durationMs * speed`，带 `retime.curve` 时按曲线源出点 `sourceOutMs` 计算，不得超过源时长）；图片无需源时长；文本片段需要 `text` 与可选 `style`。
5. 工作台拖入素材会自动复用兼容轨/新建对应类型轨（折叠兼容轨自动展开），拖到标尺/轨道行上/下半区/底部边缘/末轨空白会按槽位自动建轨；Agent 直接用命令时需自己算好轨道与落点。

```json
[
  { "type": "track.add", "track": { "id": "track-v2", "type": "video", "name": "补充画面" } },
  { "type": "clip.add", "trackId": "track-v2", "strategy": "reject", "clip": { "type": "image", "id": "clip-cover", "name": "封面图", "startMs": 0, "durationMs": 3000, "mediaId": "media-1" } }
]
```

> 轨道数组顺序 = 从底层到顶层（导出/合成按此叠放）；时间线 UI 反向展示（顶层在上）。

## 2. 剪掉空白、重排与拆分

- 删除中间片段：`clip.delete { clipId, ripple: true }`，同轨后续片段自动前移（波纹只作用于同一轨道）。
- 修剪入点/出点：`clip.trim { clipId, edge: 'start' | 'end', deltaMs | toMs, ripple }`；`deltaMs` 是相对变化量，`toMs` 是时间线绝对毫秒（`start` 边缘为新起点、`end` 边缘为新终点），二者只能传一个；不能超出源可用时长或最小帧长。
- 批量移动：一次 `clip.move { moves: [{ clipId, trackId?, startMs }], ripple: false }`，先算好不相邻/不重叠的位置；目标位置重叠会报 `conflict`；`ripple: true` 时同轨后方片段按组顺延。
- 拆分：`clip.split { clipIds?, atMs }`，`atMs` 为时间线绝对毫秒；省略 `clipIds` 会拆分所有经过该时间点的片段（遇到锁定片段会整批失败），建议传明确 `clipIds`。
- 复制：`clip.duplicate { clipId, newId?, startMs? }`；默认放到原片段末尾之后，目标位置被占用会报 `conflict`。
- 变速：`clip.setSpeed { clipId, speed }`（范围以 schema 为准），时长会按源区间自动重算，同轨后续片段整体顺延/提前，曲线时间与关键帧按比例缩放；拆分/修剪按 `sourceOutMs` 源出点校验。

## 3. 转场

- 前提：同轨紧邻且首尾相接（`A.startMs + A.durationMs === B.startMs`）；仅视觉片段支持，音频片段不支持。
- `transition.set { clipId: A.id, transition: { type: 'dissolve', durationMs: 600, params: {} } }`；清除传 `transition: null`。
- 时长下限/奇偶/上限（不超过相邻片段两倍）以命令校验为准；可用类型读 `catalog.transitions`。

## 4. 特效、调色与关键帧

- 统一效果栈（`effects`，有序执行，音频片段不支持）：
  - 通用调色：`effect.add { clipId, effect: { type: 'colorAdjust', params: { ... } } }`，可用参数与范围读 `catalog.effects` 中的 `colorAdjust` 定义。
  - 内置特效：`effect.add { clipId, effect: { type: '<catalog 中的 type>', params: { ... } } }`；未知类型或未知参数会被拒绝。
  - 更新/启用/排序：`effect.update { clipId, effectId, patch: { enabled?, params? } }`、`effect.reorder { clipId, effectId, toIndex }`、`effect.remove { clipId, effectId }`；`effect.update` 的 `params` 与现有参数合并后按 catalog 归一化。
  - 调色预设：预设列表读 `catalog.presets`；把预设参数写入 `colorAdjust` 效果（`effect.add` 或 `effect.update`）。
- 混合模式：`clip.update { clipId, patch: { blendMode } }`，枚举以 schema 为准；音频片段不支持。
- 字号/字体/描边/底板/阴影/字间距：`clip.update { clipId, patch: { style } }`；字体清单读 `catalog.fonts`。
- 关键帧：`keyframe.upsert { clipId, property, keyframe: { timeMs, value, interpolation } }`。
  - 可动画属性读 `catalog.animatable`（如 `transform.*`、`audio.volume`、`text.color`）；效果参数属性为 `effect.<type>.<param>`。
  - 关键帧 `timeMs` 必须在片段时长内；数值/颜色范围以属性定义为准；`interpolation` 与 `bezier` 约束以 schema 为准。
- 曲线：`keyframe.setCurve { clipId, property, keyframeId, interpolation, bezier? }` 调整已有帧；`keyframe.remove { clipId, property, keyframeId }` 删除。

## 5. 字幕与文本

- 文本片段：`clip.add` 到文本轨，或 `subtitle.import` 批量导入：
  `subtitle.import { cues: [{ startMs, endMs, text }], trackId?, style? }`。
- **注意**：不传 `trackId` 时优先复用未锁定的空字幕轨（`字幕`/`字幕 N`），没有可用空轨才新建唯一命名文本轨；追加到非空字幕轨要传该文本轨的 `trackId`。cues 会按开始时间排序，时间不可重叠且需满足最小帧长；条数与文本长度上限以 schema 为准。
- 字幕样式字段读 `subtitle.import` schema 与 `textStyle` 定义；样式整体替换用 `clip.update { clipId, patch: { style } }`（可含 `letterSpacing` 字间距）。
- 批量对齐（顺排/等间隔/对齐音频起点）在工作台属性面板文本区执行，底层等价于批量 `clip.move`；Agent 可直接用 `clip.move` 一次提交。
- 导出字幕可按 `subtitleFormat` 生成 SRT/VTT/ASS 或不导出；隐藏的文本片段不进入字幕与画面。
- 语音转字幕（ASR）是工作台 UI 能力（桌面端可选本地 SenseVoice 或云端默认 ASR，云端与 Web 统一），不是节点函数；不要尝试用 `node:editor*` 触发。

## 6. 音频

- 音量/淡入淡出/静音：`clip.update { clipId, patch: { volume, fadeInMs, fadeOutMs, muted } }`（视频/音频片段支持）。
- 视频原声开关：`clip.update { clipId, patch: { sourceAudioEnabled } }`（仅视频片段）。
- 轨道音量/静音/隐藏：`track.update { trackId, patch: { volume, muted, hidden } }`；音量上限以 schema 为准。
- 混音在预览端实时试听、导出端自动完成（多轨求和 + 限幅）；分离原声可在工作台右键菜单完成，Agent 也可用命令新建音频轨并放入指向同一 `mediaId` 的音频片段（需素材 `hasAudio` 为真）。
- 高级音频：`clip.update { clipId, patch: { denoise, eq, ducking } }`（仅音频片段）；`track.update { trackId, patch: { duckingSource } }` 标记语音源轨；`retime.maintainPitch` 控制变速保持音高；变速曲线 `retime.curve` 与预览/导出分段映射同源；轨道或片段 `hidden/muted` 都会静音（隐藏语音源不触发 ducking）。

## 6.1 蒙版、变速曲线、书签与素材属性（v3）

- 蒙版：`clip.update { clipId, patch: { masks: [...] } }`（仅视觉片段；rect/ellipse、归一化 `cx/cy/w/h`、`rotation`、`feather`、`invert`、`opacity`；多蒙版相乘，数量与范围以 schema 为准）。
- 变速曲线：`clip.update { clipId, patch: { retime: { maintainPitch, curve: [{ timeMs, value, interpolation }] } } }`（`value` 为相对 `clip.speed` 的倍率，范围以 schema 为准；`curve: null` 清除曲线）。
- 书签：`bookmark.add { bookmark: { id, timeMs, label, color? } }`、`bookmark.update { bookmarkId, patch }`、`bookmark.remove { bookmarkId }`；不参与导出。
- 素材属性：`media.updateMeta { mediaId, patch: { name?, tags?, favorite? } }`；轨道视图：`track.update { trackId, patch: { collapsed, height, duckingSource } }`。

## 7. 项目设置、媒体与封面

- 画幅/帧率/背景：`project.setSettings { settings: { width?, height?, fps?, background? } }`；宽高为偶数且落在 schema 范围内，fps 取 schema 枚举；背景支持纯色或模糊。
- 封面：`project.setSettings { settings: { cover: { mode: 'frame', timeMs } | { mode: 'image', mediaId } } }`；图片封面必须是图片素材；帧封面时间不能超出时间线时长。导出弹窗的 `coverOverride` 只是临时覆盖，不持久化；区间导出时封面时间会自动换算为成片相对时间并夹进区间。
- 媒体：`media.register`、`media.refresh`、`media.updateMeta`、`media.replaceSource { mediaId, source: { path?, text?, name?, origin?, source? }, meta? }`、`media.remove { mediaId, cascade }`。
  - 路径必须是工作区相对路径；`replaceSource` 只改来源字段，不会自动重新探测，元数据需用 `media.refresh` 更新或请用户在素材库重定位。
  - `media.remove` 在素材仍被片段引用且 `cascade: false` 时报 `conflict`；`cascade: true` 会级联删除片段，锁定轨会阻止级联删除。

## 8. 导出与等待

1. `editorExport { options: { width?, height?, fps?, quality?, range?, coverOverride?, mode?, audioFormat?, imageFormat?, subtitleFormat? }, wait?, timeoutMs? }`。
2. 默认值：`mode: 'video'`、`quality: 'medium'`、`subtitleFormat: 'srt'`、`audioFormat: 'm4a'`、`imageFormat: 'png'`；可用枚举以 schema 为准。
3. 导出类型：`video` 默认（MP4 + 封面 + 字幕）写回节点 `outputs.video/cover`；`audio` 仅音频（M4A/MP3，`exported.audioPath`）；`image-sequence` 图片序列（PNG/JPG，`exported.sequenceDir/sequencePattern/sequenceCount/sequenceFirstFrame`）。所有导出模式只要字幕正文非空即写回 `outputs.subtitle`（STRING，与落盘字幕文件一致、格式随 `subtitleFormat`；关闭字幕/空字幕删除），非视频模式清空旧 `outputs.video/cover`；各模式产物路径仍记录在 `editorMeta.exported`（含 `mode`），节点/工作台文案区分模式。
4. `wait` 默认 `true`，最多等待约 15 秒；`timeoutMs` 有效上限为 20 秒。若返回 `running: true`，用 `editorWait { jobId, seconds }` 接续；`seconds` 最大 20。`wait: false` 立即返回 `running: true` 与 `jobId`。
5. 完成后回报 `exported`（`mode`、`videoPath`（仅视频）、`audioPath`、`sequence*`、`coverPath`、`subtitlePath`）、`clipCount/mediaCount/durationMs` 与 `editorMeta.exported`；节点 `outputs.subtitle` 为对应字幕正文（STRING）。
6. 导出使用开始时的文档快照，期间可继续编辑与预览；缺失素材会阻断导出；导出参数校验失败或返回 `unsupported` 时不要原样重试，根据错误调整。
7. 产物版本化输出到 `export/` 目录；成功回填后旧版本会被 best-effort 清理，不要手工覆盖/删除产物文件。

## 9. 撤销与重做

- `editorUndo { steps }` / `editorRedo { steps }`（步数以 schema 为准，通常 1–20）；批量命令按整批撤销；返回实际执行的 `undone`/`redone` 步数（历史不足时小于请求步数）。
- 导出不会进入撤销历史；文档修改才会；Agent 与工作台 UI 共用同一撤销栈，撤销前先确认不会覆盖用户刚做的修改。