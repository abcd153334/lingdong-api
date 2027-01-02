---
name: video-editing
display_name: 剪辑工作台2.0 操作
description: 用于剪辑工作台2.0节点的多轨剪辑、特效调色转场、字幕、关键帧与成片导出；当用户要剪辑画布上的视频或操作剪辑工作台节点时使用。
version: 1.1.0
metadata:
  agents: [canvas]
  kind: capability
---

# 剪辑工作台2.0 操作

通过「剪辑工作台2.0」节点的 `node:editor*` 函数完成从素材整理到成片导出的完整剪辑流程。本技能负责流程、能力边界与组合方式；**字段名、参数范围、枚举、限额与返回值以 `getNodeTools` 返回的 schema 和 `editorState({ include: ['catalog'] })` 为准**，不要凭记忆硬写。

## 适用边界

- 只操作画布上的 `remote-editorNode`（剪辑工作台2.0 节点）。
- 读取走 `editorState`，修改走 `editorApply`（或 `editorUndo/editorRedo`），导出走 `editorExport/editorWait`；禁止直接读写 `editor.json`、画布 JSON 或其他工作区文件，不修改画布结构。
- 节点函数通过 `nodeTools({ nodeId, name: 'node:editorState', args: {...} })` 调用；函数名必须来自 `getNodeTools` 返回的 `node:editor*` 清单，参数必须符合对应 schema。
- 不凭展示名或经验猜 ID、枚举与参数范围；状态里没有的 ID 不使用，不确定时先问用户。

## 工具与调用方式

| 函数 | 用途 | 关键点 |
|---|---|---|
| `node:editorOpen` | 打开该节点的全屏剪辑工作台并返回状态摘要 | 文档无内容时按连线素材自动铺轨；已有文档不重置；已被其他节点/标签页打开会失败 |
| `node:editorState` | 读取状态切片：`summary`（默认）/ `media` / `tracks` / `catalog` / `export` | 列表用 `cursor` + `limit` 分页；单响应上限 64KiB，超限返回 `truncated` 与 `next` 提示 |
| `node:editorApply` | 原子提交一批剪辑命令（1–50 条） | 任一命令失败整批回滚并返回 `code/index/message`；`dryRun: true` 只预检不落盘；正式提交会等待保存，保存失败/冲突会报错并返回 `saved` 语义 |
| `node:editorUndo` / `node:editorRedo` | 撤销 / 重做（1–20 步） | 与工作台 UI 共用撤销栈；导出不进历史；返回实际撤销/重做步数 `undone`/`redone` |
| `node:editorExport` | 启动成片 / 仅音频 / 图片序列导出 | 默认等待最多 15 秒；`timeoutMs` 有效上限 20 秒；`wait: false` 立即返回 `jobId`；缺失素材阻断导出 |
| `node:editorWait` | 继续等待进行中的导出任务 | `jobId` 省略时取当前活动任务；`seconds` 1–20；超时返回 `running/progress`，不轮询 |

调用前先用 `getNodeTools` 确认函数与参数：`getNodeTools({ nodeIds: [nodeId], brief: true })` 只返回函数名与描述，**不返回 parameters**；需要完整参数时省略 `brief`，或用 `names: ['node:editorApply', ...]` 精确查询。分页时留意 `cursor`、`remainingNodeTools` 与截断提示。

## 状态读取策略

1. **先读 `summary`**（`editorState({})` 或 `include: ['summary']`）：关注 `nodeId`、`schemaVersion`、`revision`、`settings`、`mediaCount`、`clipCount`、`durationMs`、`trackCount`、`status`、`exported`、`missingPaths`、`dirty`、`canUndo`、`canRedo`、`ready`、`loading`、`loadFailed`、`loadError`、`saving`、`saveError`、`conflict`、`conflictRevision`。`loadFailed/loadError` 表示文档加载失败（不是空文档）；`conflict/saveError` 表示保存冲突或失败，出现时先停下请用户处理，不要继续写入。
2. **工作台打开时** `summary.workbench` 会附带实时上下文：`selectedClipIds`、`primaryClipId`、`playheadMs`、`playing`、`scrubbing`、`preview`（就绪/尺寸/占位帧/缺失层/解码器统计等）与 `error`。它反映用户当前选择与播放头，不等于文档真相；操作前仍要用状态里的真实 ID 复核。
3. **按需读切片**：素材用 `include: ['media']`（默认每页 50）；片段用 `include: ['tracks']` 并传 `trackId`（返回该轨片段，默认每页 20）或 `clipIds`（最多 50 个）；不传 `trackId/clipIds` 时只返回轨道摘要（不含片段）。
4. **参数定义读 `catalog`**：`effects`（含通用调色 `colorAdjust` 与内置特效的参数定义）、`presets`、`transitions`、`fonts`、`animatable`（可动画属性唯一清单）。不要从记忆里猜效果类型、参数范围或可动画属性。
5. **导出状态读 `export`**：`exporting`、`progress`、`error`、`exported`、`missingPaths`。需要确认历史产物时读 `summary.exported` 或 `export.exported`。
6. 响应被 `truncated` 截断时，缩小 `include` 或改用 `trackId` / `cursor` / `limit` 分页，不要原样重试。

## 标准流程

1. **定位节点**：`findCanvasNodes({ types: ['remote-editorNode'], selectedOnly: true })`；优先当前选中节点；多个仍不唯一时 `askUser` 让用户确认。不要操作其他节点或自行新建剪辑节点。
2. **读取函数**：`getNodeTools({ nodeIds: [nodeId], brief: true })` 枚举 `node:editor*`；需要参数时精确查询。
3. **读取状态**：先 `summary`，再按任务需要读 `media` / `tracks` / `catalog` / `export`；记下真实 `mediaId`、`trackId`、`clipId`、时长、画幅、帧率与导出状态。
4. **规划命令**：用状态里的真实 ID 与目录参数规划命令；新增视频/音频片段时 `sourceDurationMs` 要覆盖实际消耗的源区间（常量速度约 `durationMs * speed`；带变速曲线按曲线源出点计算，不得超过源时长）；图片片段不需要源时长；文本片段要 `text` 与可选 `style`。
5. **预检与提交**：复杂或批量命令可先 `editorApply({ commands, dryRun: true })` 预检；正式提交用 `editorApply({ commands })`。失败时读返回的 `index/code/message`，只修正对应命令后重试，不盲目整批重发。
6. **复核**：`editorState` 只取需要的切片，核对 `revision`、`clipCount`、`durationMs` 与关键片段/轨道字段。需要回退时用 `editorUndo/editorRedo`，不要用删除重建代替撤销。
7. **导出前核对**：核对画幅/帧率/背景/封面（`project.setSettings`）、导出区间、字幕格式、导出模式、缺失素材与已有成片；覆盖已有成片或用户未明确要求导出时先确认。
8. **导出与等待**：`editorExport({ options, wait: true })`；返回 `running: true` 时用 `editorWait({ jobId })` 接续等待，不轮询。完成后按实际返回汇报产物路径、模式与摘要。
9. **汇报**：说明实际改动、当前时长、产物路径（视频/封面/字幕/仅音频/图片序列）以及未完成或异常项。

## 工作台能力地图（文档 v3）

- **文档与轨道**：文档为 v3（旧版自动迁移）；`tracks` 数组顺序 = 从底层到顶层，时间线 UI 反向展示。轨道类型有 `video | image | text | audio`：`video` 轨接受视频与图片，`image` 轨只接受图片，`text`/`audio` 各自专用。`track.add` 追加到顶层，调整层级用 `track.move`；锁定轨道/含锁定片段的轨道不能删除。
- **片段**：`video | image | text | audio`。视觉片段支持 `transform`、`crop`、`blendMode`、`masks`、统一 `effects` 栈与关键帧；文本片段支持 `text`、`style`（含字体、字号、颜色、描边、底板、阴影、字间距等）；视频/音频支持 `volume`、淡入淡出、`muted`、`retime`（变速曲线与保持音高）；视频支持 `sourceAudioEnabled`；音频额外支持 `denoise`、`eq`、`ducking`。
- **效果与转场**：片段只有有序 `effects` 栈（无旧 `filters` 字段），通用调色为 `colorAdjust`；音频片段不支持特效/滤镜与转场。转场仅用于同轨首尾相接的视觉片段，时长约束与可清除方式以 schema 为准。
- **关键帧与蒙版**：可动画属性以 `catalog.animatable` 为准，效果参数属性为 `effect.<type>.<param>`，文字颜色为 `text.color`；关键帧时间落在片段时长内。蒙版仅视觉片段，支持矩形/椭圆、归一化坐标、旋转、羽化、反相、强度，多蒙版相乘。
- **媒体**：`media.register`、`media.refresh`、`media.updateMeta`（名称/标签/收藏）、`media.replaceSource`、`media.remove`。路径必须是工作区相对路径；`replaceSource` 只改来源字段，不会自动重新探测元数据，必要时配合 `media.refresh` 更新元数据或请用户在素材库重定位；被片段引用的素材删除需要 `cascade` 或先删片段，锁定轨会阻止级联删除。
- **字幕与文本**：`subtitle.import` 批量导入 cues（时间不可重叠，按时间排序）；**不传 `trackId` 时优先复用未锁定的空字幕轨（`字幕`/`字幕 N`）**，没有可用空轨才新建唯一命名文本轨；追加到非空字幕轨要传该轨 `trackId`；隐藏的文本片段不进入导出字幕与画面。语音转字幕（ASR）是工作台 UI 能力（桌面端可选本地 SenseVoice 或云端默认 ASR，云端与 Web 统一），不是节点函数，不要尝试用 `node:editor*` 调用它。
- **项目设置**：`project.setSettings` 可改画幅宽高、帧率、背景（纯色或模糊）、封面（时间线帧或图片素材）；宽高、帧率枚举与封面合法性约束以 schema 与命令校验为准。
- **书签**：`bookmark.add/update/remove` 用于时间线定位与吸附，不参与导出。
- **预览与导出**：工作台与节点卡使用浏览器实时预览（无需生成预览文件）；导出由 FFmpeg 完成，使用导出开始时的文档快照，期间继续编辑不会影响当前任务。缺失素材只阻断导出，不阻断预览与编辑；节点输出为 `video`/`cover`/`subtitle`（`subtitle` 为 STRING 字幕文本）：`video` 模式回填 `outputs.video/cover`，所有模式只要字幕正文非空即回填 `outputs.subtitle`（关闭字幕/空字幕删除），非视频模式清空旧 `outputs.video/cover`；各模式产物路径仍记录在 `editorMeta.exported` 中。

## 常见配方与细则

- 命令组合、v3 特性配方（蒙版/变速曲线/ducking/EQ/降噪/书签/标签收藏/字幕/媒体/导出模式）见 `references/command-recipes.md`。
- 叙事节奏、画面安全、声音、字幕与导出核对准则见 `references/editing-guidelines.md`。
- 需要精确字段时，优先读 `getNodeTools` 的 schema 与 `editorState.catalog`，不要复制本文或配方里的示例字面量当作完整定义。

## 异常处理

- **命令失败**：`invalid` 参数不合法、`notFound` ID 不存在、`conflict` 重叠/锁定/转场/重复冲突、`limit` 超出上限、`unsupported` 文档版本或能力不支持；按返回 `index/code/message` 修正对应命令后重试，不盲目重发。
- **锁定**：片段锁定或所在轨道锁定时，片段级修改会被拒绝；轨道级参数（音量/静音/隐藏/折叠/重命名/高度）不受锁定限制；需要解锁时先向用户确认。
- **缺失素材**：报告 `missingPaths` 对应片段与路径，请用户重新关联/导入或确认删除对应片段；不要绕过缺失检查导出。
- **导出忙/超时**：同一节点已有导出任务时先等待或请用户取消；`editorWait` 超时如实返回进度与 `jobId`，继续等待而不是轮询或伪造成功。
- **能力不可用/尺寸超限**：如实说明当前环境不支持导出或体积风险，建议缩短时长、降低规格或调整模式，不自行降规格或改用户未同意的参数。
- **加载失败/保存冲突**：`editorOpen` 在 `loadFailed` 时会直接报错，`editorState.summary` 的 `loadFailed/loadError/saveError/conflict` 也会给出原因；此时禁止继续 `editorApply`/导出，先请用户在工作台处理加载错误或保存冲突。如果用户说已有剪辑却读到空文档，同样先停下核对 `loadFailed` 与工作台提示，不要在空文档上写入。

## 质量清单

- [ ] 时间线无重叠、无缺失素材（缺失会阻断导出）。
- [ ] 画幅/帧率/背景/封面与目标平台和用户确认一致；竖屏已检查安全区。
- [ ] 文本无错别字、时长覆盖可读时间；字幕与口播对齐、无隐藏字幕遗漏。
- [ ] 音量不过载、淡入淡出不突兀；轨道/片段静音与隐藏符合预期。
- [ ] 转场与特效克制、只用于需要的片段；调色参数来自 catalog 范围。
- [ ] 导出前确认区间、封面、字幕格式、导出模式与输出规格；覆盖已有成片前已征得同意。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-editing", path: "references/..." })`。