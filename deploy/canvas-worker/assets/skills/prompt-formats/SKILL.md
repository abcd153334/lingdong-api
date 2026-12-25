---
name: prompt-formats
display_name: 提示词结构规则
description: 画布生成提示词前必读：按模型选择 Seedance、MiniMax H3、通用视频、资产图与剧本的结构规则与交稿自查。当要写生成提示词或核对格式时使用。
version: 1.1.0
metadata:
  category: 提示词
  agents: [canvas]
  kind: capability
---

# 提示词结构规则

写生成提示词之前先读所选模型的那一份。一条片只用一套视频格式，不并排执行两种。声音路线（原生对白 / 参考音色 / 外部配音）先在 `video-methods` 的声音方法第零节按实际能力与素材定好；本包只负责把既定路线按所选模型格式写出。涉及对白、声音或音色参考的视频提示词，必须同时读该模型格式文件的台词、声音与参考绑定部分。

## 适用范围

只服务画布模式（`/canvas`）。可视化创作的分镜媒体提示词由独立链路（`storyboard-media-prompt-engineer` / `storyboard_media_prompt_v1`）处理，不共用本包；不要输出 `prompt_core` / `video_generation_prompt` 二键 JSON，不要使用 `@图片N` / `@音频N` 语法或系统注入格式块。

## 什么时候用

写视频提示词、资产图提示词、剧本正文之前，以及交稿前核对格式与自查清单时。

## 模型 → 格式文件映射（唯一）

按目标模型的 `modelId`（归一为小写、空白/下划线折成 `-`）选择：

| 模型 `modelId` 归一后命中 | 视频格式文件 |
|---|---|
| `minimax-h3` 或 `minimaxh3`（可带 `-` 后缀，如 `minimax_h3`） | [MiniMax H3 提示词结构](references/workflow/methods/formatRules/minimaxH3.md) |
| 包含 `seedance` | [Seedance 提示词结构](references/workflow/methods/formatRules/seedance.md) |
| 其它视频模型 | [通用视频提示词结构](references/workflow/methods/formatRules/generic.md) |

资产图与剧本另按下列文件，不套用视频格式：

| 文件 | 适用 |
|---|---|
| [资产图提示词结构](references/workflow/methods/formatRules/assets.md) | 角色板、场景图、道具板的模板与槽位 |
| [剧本格式](references/workflow/methods/formatRules/script.md) | 只写看得见听得到的；格式与交稿自检 |

系统提示会给出视频模型的 `modelId` 与 `promptFamily`（`minimax_h3` / `generic`）；`promptFamily=minimax_h3` 时读 MiniMax H3 文档，其余按上表。句子层规则（怎么把画面写成句子）在 `video-methods` 的 `skill://video-methods/references/workflow/methods/promptWriting.md`。

## 引用语法

- 非 H3 模型（Seedance / 通用）：节点提示词写 `{{ref N}}`；编号必须来自节点 `references` / `referenceOrder`，与系统给出的参考顺序一致，不跳号、不臆造。
- H3 模型：节点提示词直接写官方标签 `<Subject N>` / `<Picture N>` / `<Video N>` / `<Audio N>`，不写 `{{ref N}}`；编号按节点 `references` / `referenceOrder` 对应：首/尾帧 → `<Picture 1>` / `<Picture 2>`，其它图片按图片槽位顺序 → `<Subject N>`，视频 → `<Video N>`，音频 → `<Audio N>`。
- H3 提示词不要写 `@图片N` / `@音频N`；交稿前核对标签编号与节点引用顺序一致，不残留 `{{ref N}}`，不自创编号。

## 交稿自查

每份视频格式文件末尾都有「交稿自查」清单：交稿时一项一行照着写，每项一句依据，没核的写「未核」；没附自查不算交稿。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "prompt-formats", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
