# 文本槽与控制槽

## 文本槽

一个输入是文本槽，当且仅当至少满足一条：

- 声明类型 `STRING`，且带 `multiline` / `dynamicPrompts` / `placeholder`；
- 名称 / tooltip / 节点描述命中 prompt / text / positive / description / 提示词；
- 当前值是长文本（多行或 ≥6 个词），且不是媒体文件名；
- 上游输出类型是 `STRING`。

生成节点的文本输入是连线时，沿连线向上找最近的可写文本槽；多条候选时优先正向 conditioning 路径。
负向提示词不参与写入，除非生成节点只有负向文本槽且 tooltip 明确。

## 控制槽

| 角色 | 典型信号 |
|---|---|
| duration | `length` / `seconds` / `duration` / `frames` / 时长 / 秒 |
| width | `width` / `w` / 宽 |
| height | `height` / `h` / 高 |
| aspect | `aspect_ratio` / `ratio` / 画幅 |
| megapixels | `megapixels` / `mp` / 百万像素 |
| seed | `seed` / `noise_seed` / 随机种子 |

控制槽必须是 INT/FLOAT（或图内数字字面量）。宽高通常由上游选择器决定，写选择器而不是生成节点；
写生成节点会切断图内已有派生链。

## 生成节点

生成节点 = 有文本槽 + duration/width/height 控制槽，且不是保存/预览/loader。
如果它的输出被另一个候选当 prompt/宽高/时长用，它是参数汇聚节点，不是生成节点。
