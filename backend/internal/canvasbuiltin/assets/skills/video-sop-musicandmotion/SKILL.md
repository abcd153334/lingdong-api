---
name: video-sop-musicandmotion
description: MV、歌词视频、卡点混剪、动态海报、片头、预告片。当用户要做音乐或动效类视频时使用。
metadata:
  category: 场景
  displayName: 音乐与动效 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 音乐与动效 SOP

让人跟着节奏走：歌曲 MV、卡点混剪、预告片、片头包装、歌词版 MV、动态海报包装。

## 什么时候用

用户要以音乐或品牌节奏为主做片子，或要预告片、片头、海报动效时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [歌曲MV](references/workflow/sop/musicAndMotion/musicVideo.md) | 一首完整的歌配一套画面，两边都成立 |
| [卡点混剪](references/workflow/sop/musicAndMotion/beatSyncedMontage.md) | 关掉声音看画面，切点仍像踩在鼓上 |
| [预告片](references/workflow/sop/musicAndMotion/trailer.md) | 控制信息：给什么、藏什么、误导什么 |
| [片头包装](references/workflow/sop/musicAndMotion/titleSequence.md) | 可复用资产，第二支片子拿去直接套 |
| [歌词版MV](references/workflow/sop/musicAndMotion/lyricVideo.md) | 画面主体是文字本身，字号与出现方式就是运镜 |
| [动态海报包装](references/workflow/sop/musicAndMotion/animatedPoster.md) | 把一张海报动起来，3–5 秒、一个动作、一个循环点 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-musicandmotion", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
