---
name: video-sop-foodandlifestyle
description: 美食视频、生活 Vlog、产品开箱、探店。当用户要做美食或生活类视频时使用。
metadata:
  category: 场景
  displayName: 美食与生活 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 美食与生活 SOP

让人想吃、想试、想关注：美食制作、探店、生活 Vlog、好物开箱。

## 什么时候用

用户要做吃、玩、日常类内容，或做店铺探访、开箱测评时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [美食制作](references/workflow/sop/foodAndLifestyle/cookingVideo.md) | 这道菜现在能不能做出来、看起来有多好吃 |
| [探店](references/workflow/sop/foodAndLifestyle/venueVisit.md) | 替观众决定值不值得来、什么时候来、点什么 |
| [生活Vlog](references/workflow/sop/foodAndLifestyle/lifestyleVlog.md) | 拍这一天里的一处变化，不拍流水账 |
| [好物开箱](references/workflow/sop/foodAndLifestyle/productUnboxing.md) | 决策型或解压型二选一，两边都占就是四不像 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-foodandlifestyle", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
