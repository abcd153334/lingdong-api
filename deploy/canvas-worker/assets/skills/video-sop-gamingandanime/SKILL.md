---
name: video-sop-gamingandanime
description: 游戏宣传、实况剪辑、角色短片、粉丝二创。当用户要做游戏或动漫类视频时使用。
metadata:
  category: 场景
  displayName: 游戏与动漫 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 游戏与动漫 SOP

让人想玩、想追角色：游戏 PV、实况剪辑、角色短片、二创混剪。

## 什么时候用

用户要做游戏、二次元内容，或做角色向短片、混剪二创时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [游戏PV](references/workflow/sop/gamingAndAnime/gamePromo.md) | 只干一件事：让人想玩；实机还是 CG 决定可信度 |
| [实况剪辑](references/workflow/sop/gamingAndAnime/gameplayEdit.md) | 剪结果不剪过程，画面里要有「我在玩」的证据 |
| [角色短片](references/workflow/sop/gamingAndAnime/characterShort.md) | 只回答他是谁，靠一个只有他会做的选择让人记住 |
| [二创混剪](references/workflow/sop/gamingAndAnime/fanEdit.md) | 用别人的画面说自己的话，必须有加进去的东西 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-gamingandanime", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
