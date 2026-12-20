---
name: prompt-formats
description: 写生成提示词前必读：Seedance、MiniMax H3、资产图、剧本的结构规则与交稿自查清单。当要写生成提示词或交稿核对时使用。
metadata:
  category: 提示词
  displayName: 提示词结构规则
  agents: [canvas]
  kind: capability
  version: 1.0.0
---

# 提示词结构规则

写生成提示词之前先读所选模型的那一份。一条片只用一套视频格式，不并排执行两种。

## 什么时候用

写视频提示词、资产图提示词、剧本正文之前，以及交稿前核对格式与自查清单时。

## 目录

| 文件 | 适用 |
|---|---|
| [Seedance 提示词结构](references/workflow/methods/formatRules/seedance.md) | Seedance 视频提示词：块序、标签、参考绑定、镜头标记、锁句、容量、多段拼接 |
| [MiniMax H3 提示词结构](references/workflow/methods/formatRules/minimaxH3.md) | MiniMax H3 视频提示词：按时间轴顺序读、音画同遍生成、情绪写成部位与程度 |
| [资产图提示词结构](references/workflow/methods/formatRules/assets.md) | 角色板、场景图、道具板的模板与槽位 |
| [剧本格式](references/workflow/methods/formatRules/script.md) | 只写看得见听得到的；格式与交稿自检 |

换了别的模型、没有对应文件时，参照最接近的一份写，并告诉用户生成前先试 1 条。句子层规则（怎么把画面写成句子）在 `video-methods` 的 `skill://video-methods/references/workflow/methods/promptWriting.md`。

## 交稿自查

每份视频格式文件末尾都有「交稿自查」清单：交稿时一项一行照着写，每项一句依据，没核的写「未核」；没附自查不算交稿。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "prompt-formats", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
