---
name: video-sop-shortdrama
description: 竖屏短剧、横屏短剧、AI 漫剧、动态漫、互动剧、情景喜剧：当用户要做短剧/漫剧/连续剧时使用。
metadata:
  category: 场景
  displayName: 短剧 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 短剧 SOP

让人想看下一集：竖屏短剧、横屏短剧、AI 漫剧、动态漫、单元情景剧、互动剧。

## 什么时候用

用户要做短剧、漫剧、连续剧、情景剧或互动剧时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [竖屏短剧](references/workflow/sop/shortDrama/portraitDrama.md) | 一集 60–90 秒的竖屏连续剧，靠集尾钩子让人想看下一集 |
| [横屏短剧](references/workflow/sop/shortDrama/landscapeDrama.md) | 单集 5–20 分钟、集内起承转合完整的横屏连续剧 |
| [AI漫剧](references/workflow/sop/shortDrama/aiComicDrama.md) | 用视频模型生成连续画面的连载漫剧，跨镜是同一张脸 |
| [动态漫](references/workflow/sop/shortDrama/motionComic.md) | 静帧加确定性图层运动的漫画视频，成本在画与排 |
| [单元情景剧](references/workflow/sop/shortDrama/episodicSitcom.md) | 每集独立故事，靠固定人物、空间与规则撑一季 |
| [互动剧](references/workflow/sop/shortDrama/interactiveDrama.md) | 观众在播放中做选择、立刻看到不同后果的分支剧 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-shortdrama", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
