---
name: video-methods
display_name: 创作方法论
description: 写故事、分镜、资产、提示词写法、脚本旁白、分段拼接、生成修订、画布交付、光影、表演、声音路线时读。当处于对应创作阶段需要方法时使用。
version: 1.0.0
metadata:
  category: 方法
  agents: [canvas]
  kind: capability
---

# 创作方法论

各自独立的方法文件，按当前阶段读对应的一份，不预先全读。

## 什么时候用

写故事、剧本、脚本旁白、资产设计、镜头设计、提示词句子、分段拼接、表演动作、光色、声音、生成返修、画布交付时，由 SOP 第六节或流程点名调用。

## 目录

| 文件 | 什么时候读 |
|---|---|
| [故事与剧作](references/workflow/methods/storyDevelopment.md) | S1 叙事类：从想法或小说写出能一集接一集看的剧本 |
| [脚本与口播](references/workflow/methods/scriptsAndNarration.md) | S1 非叙事类：宣传片、广告、解说、纪实、包装的脚本 |
| [资产设计](references/workflow/methods/assetDesign.md) | S2–S3：哪些东西做成资产、板与参考怎么设计、怎么测怎么改 |
| [镜头设计](references/workflow/methods/shotDesign.md) | S4：每一镜的画面决定（景别、焦段、构图、运镜、站位） |
| [表演与动作](references/workflow/methods/actingAndMovement.md) | S4 画面里有人：把表演与动作写成镜头里可执行的指令 |
| [光与色](references/workflow/methods/lightingAndColor.md) | 资产与镜头共用：颜色分层、光从哪来、怎么写进提示词、跨镜不跳 |
| [声音](references/workflow/methods/sound.md) | S4 写对白/声音前先定声音路线（原生 / 参考音色 / 外部配音）；S4 提示词里的声音；S6 补齐、混音、字幕 |
| [提示词写法](references/workflow/methods/promptWriting.md) | S4 写任何生成提示词（视频、资产图）的句子层规则 |
| [分段与装配](references/workflow/methods/segmentationAndAssembly.md) | S0 估时长、S4 拆分镜：几条、每条几镜、在哪秒切、跨条怎么接 |
| [生成与返修](references/workflow/methods/generationAndRevision.md) | S5：预算与过线标准、一镜不对时归到哪层、什么时候止损 |
| [画布与交付](references/workflow/methods/canvasAndDelivery.md) | S5–S7：画布怎么读、截断、确认/授权/采用、提示词版本、台账与交付 |

块怎么排、标签怎么写按所用模型的结构规则，在 `prompt-formats` 技能包里。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-methods", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://prompt-formats/references/workflow/methods/formatRules/seedance.md`
→ `skillOperator({ action: "read", name: "prompt-formats", path: "references/workflow/methods/formatRules/seedance.md" })`。
