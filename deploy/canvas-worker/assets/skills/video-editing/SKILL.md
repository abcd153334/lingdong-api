---
name: video-editing
description: 用于剪辑台 Pro 节点的多轨剪辑、特效滤镜转场、字幕、关键帧与成片导出；当用户要剪辑画布上的视频或操作剪辑台节点时使用。
metadata:
  displayName: 剪辑台操作
  agents: [canvas]
  kind: capability
  version: 1.0.0
---

# 剪辑台操作

通过「剪辑台 Pro」节点的 `node:editor*` 函数完成从素材整理到成片导出的完整剪辑流程。

## 适用边界

- 只操作画布上的 `remote-editorNode`（剪辑台 Pro 节点）。
- 不直接读写 `editor.json`、画布 JSON 或其他工作区文件；不修改画布结构。
- 参数 schema 以 `getNodeTools` 实际返回为准；本技能只描述流程与配方，不复制字段表。
- 批量修改必须走 `editorApply` 原子批处理（单批 ≤50 条）。

## 标准流程

1. **定位节点**：`findCanvasNodes({ types: ['remote-editorNode'] })`；若多于一个且无法从选中态唯一判断，`askUser` 让用户确认。
2. **读取函数**：`getNodeTools({ nodeIds: [nodeId], brief: true })`，确认可用的 `editor*` 函数与参数。
3. **读取状态**：`node:editorState({ include: ['summary', 'media', 'tracks', 'catalog', 'export'] })`，记下 media/track/clip ID、时长、目录参数定义。
4. **规划命令**：用状态里的真实 ID 与目录参数规划命令；新增片段时 `sourceDurationMs` 取素材时长或 `durationMs * speed`。
5. **提交修改**：`node:editorApply({ commands })`；失败时读取返回的 `index/code/message` 只修正对应命令后重试。
6. **复核**：`node:editorState` 只取需要的切片复核结果，不重复整份读取。
7. **导出**：核对画幅/帧率/区间/封面/字幕；需要用户确认时先确认，然后 `node:editorExport({ options, wait: true })`；未完成则用 `node:editorWait({ jobId })` 接续等待。
8. **汇报**：说明实际改动、成片路径、封面与字幕结果，以及任何未完成或异常项。

## 工具使用规范

- 撤销：`node:editorUndo / editorRedo({ steps })`，最多 20 步。
- 预览：工作台打开时自动生成，不需要主动触发。
- 状态分页：`editorState` 列表默认 ≤50 条，可用 `cursor/limit` 翻页；单次响应 ≤64KiB。
- 错误码含义：`invalid` 参数不合法、`notFound` ID 不存在、`conflict` 重叠/锁定冲突、`limit` 超出上限、`unsupported` 文档版本或能力不支持。
- 修改前后都调用 `editorState` 校验关键字段（如时长、片段数），避免累积错误。

## 常见配方

- **去空白/拼接**：按素材顺序用 `clip.add`（`strategy: 'reject'` 或 `'append'`）铺轨；剪掉多余段用 `clip.trim` + `ripple: true`。
- **图文解说**：图片片段默认 4 秒，与音频/文本按时间对齐；文本片段用 `text`/`style`，字幕用 `subtitle.import`。
- **字幕对齐**：`subtitle.import` 批量导入 cues；已有文本轨冲突时新建轨道或先调整时间。
- **转场**：仅同轨首尾相接的相邻片段可设 `transition.set`，时长 200ms 起、偶数且不超过相邻片段两倍。
- **调色**：`filter.add { type: 'adjust', params }`，参数范围见 `catalog.filters`；预设参数用配方表。
- **竖屏**：`project.setSettings { width: 1080, height: 1920 }`，再检查图片/文本缩放与安全区。
- **封面**：`project.setSettings { cover: { mode: 'frame', timeMs } }` 或 `{ mode: 'image', mediaId }`。

更细的命令配方与剪辑准则见 `references/command-recipes.md` 与 `references/editing-guidelines.md`。

## 质量清单

- [ ] 时间线无重叠、无缺失素材（缺失会阻断导出）。
- [ ] 画幅/帧率与目标平台匹配；竖屏 9:16 已检查安全区。
- [ ] 文本无错别字、时长覆盖可读时间；字幕与口播对齐。
- [ ] 音量不过载（0–2 上限，建议主轨 0.8–1）；淡入淡出不突兀。
- [ ] 转场不过度（相邻片段两倍时长内）。
- [ ] 导出前确认区间、封面与输出规格。

## 异常处理

- **缺失素材**：报告片段与路径，请用户重新关联/导入，或先删除对应片段。
- **队列忙/超时**：如实说明，建议缩短时长或降低规格后重试。
- **能力不可用**：告知当前环境不支持导出/预览，不伪造成功。
- **尺寸超限**：估算超过 200MB 时建议缩短时长或降低分辨率/质量。
