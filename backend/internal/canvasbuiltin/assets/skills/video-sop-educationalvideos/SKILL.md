---
name: video-sop-educationalvideos
description: 课程视频、影视解说、访谈播客、讲座切片、科普讲解、技能教程。当用户要做教育科普类视频时使用。
metadata:
  category: 场景
  displayName: 教育科普 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 教育科普 SOP

让人懂：科普讲解、技能教程、课程视频、影视解说、访谈播客、直播讲课剪辑。

## 什么时候用

用户要把一个道理或操作讲清楚、做课程、解说影视作品、剪访谈或讲课回放时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [科普讲解](references/workflow/sop/educationalVideos/scienceExplainer.md) | 一条能被人转述的解释链：现象、为什么、什么情况下不成立 |
| [技能教程](references/workflow/sop/educationalVideos/skillTutorial.md) | 照着做能复现：每步写成动作、可见结果、判断标准 |
| [课程视频](references/workflow/sop/educationalVideos/courseVideo.md) | 章 → 节 → 知识点，能被学完的结构 |
| [影视解说](references/workflow/sop/educationalVideos/filmCommentary.md) | 用别人的作品讲自己的判断 |
| [访谈播客](references/workflow/sop/educationalVideos/interviewPodcast.md) | 从对话里剪出判断链，信息藏在追问里 |
| [直播讲课剪辑](references/workflow/sop/educationalVideos/lectureClips.md) | 把讲完的课重新切成能独立看的东西 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-educationalvideos", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
