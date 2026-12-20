---
name: video-sop-documentariesandevents
description: 个人/流程/旅行/婚礼纪录片、年度活动回顾、活动开场。当用户要做纪录片或活动类视频时使用。
metadata:
  category: 场景
  displayName: 纪录片与活动 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 纪录片与活动 SOP

让人记住这件事：人物纪实、过程纪录、活动开场、年会回顾、婚礼纪实、旅行纪录。

## 什么时候用

用户要记录真实的人、事、活动，或做现场播放、年度回顾时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [人物纪实](references/workflow/sop/documentariesAndEvents/personalDocumentary.md) | 一个真实的人、一件真实发生或正在发生的事 |
| [过程纪录](references/workflow/sop/documentariesAndEvents/processDocumentary.md) | 一件东西从 A 状态变到 B 状态、中间有可见步骤 |
| [活动开场](references/workflow/sop/documentariesAndEvents/eventOpening.md) | 现场播放的舞台装置，只在一个晚上、一块屏上生效 |
| [年会回顾](references/workflow/sop/documentariesAndEvents/annualEventRecap.md) | 一年的事讲给内部人听：谁被看见、哪件事算数 |
| [婚礼纪实](references/workflow/sop/documentariesAndEvents/weddingDocumentary.md) | 一天里不能再来的那几个瞬间，没有补拍机会 |
| [旅行纪录](references/workflow/sop/documentariesAndEvents/travelDocumentary.md) | 一段行程里一个人被改变的那一点 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-documentariesandevents", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
