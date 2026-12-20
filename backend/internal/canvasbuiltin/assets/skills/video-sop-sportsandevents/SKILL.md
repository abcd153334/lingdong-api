---
name: video-sop-sportsandevents
description: 赛事集锦、赛事预告、应援视频、体育教学。当用户要做体育或赛事类视频时使用。
metadata:
  category: 场景
  displayName: 体育与赛事 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 体育与赛事 SOP

让人热血、让学生动作：赛事集锦、运动教学、赛事预告、球迷应援。

## 什么时候用

用户要做比赛、运动相关内容，或做赛前造势、球迷向内容时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [赛事集锦](references/workflow/sop/sportsAndEvents/eventHighlights.md) | 只做已发生的事的排序，静音看得出谁赢了 |
| [运动教学](references/workflow/sop/sportsAndEvents/sportsTutorial.md) | 纠错题：核心交付是正确与错误的同机位对照 |
| [赛事预告](references/workflow/sop/sportsAndEvents/eventPreview.md) | 静音只看字能说出谁打谁、几号几点、在哪看 |
| [球迷应援](references/workflow/sop/sportsAndEvents/fanSupport.md) | 一句口号、几个球迷瞬间、一次集体爆发 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-sportsandevents", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
