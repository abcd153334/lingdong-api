# 失败复现手册：矩阵没过时按这个顺序做

读这份文档的时机：`adapter.propose` / `adapter.patch` 被拒，或矩阵有失败格。`diagnostics.md` 讲「错误码是什么意思」，本文讲「手先动哪里」。

## 一、先读失败格，不要先改方案

矩阵结果里每一格都带 `mode / tier / aspect / durationSec / images / audios` 与错误码。先回答三个问题：

1. **失败是「全部格」还是「部分格」？**
   - 全部格：多半是 `mode` 声明错了，或生成节点根本没定位对。
   - 部分格：多半是某个具体维度（某档位、某画幅、某时长）没声明全。
2. **失败格的 `images` / `audios` 是多少？**
   - 0 张失败、≥1 张通过 → `refImages.min` 写成了 0 或 1 的边界弄反。
   - 上限附近失败 → 容量声明超过了真实槽位。
3. **错误码是 `INVALID_REQUEST` 还是 `NOT_REJECTED`？**
   - `INVALID_REQUEST`：本该通过却失败 → 声明与图不一致。
   - `NOT_REJECTED`：本该拒绝却没拒绝 → 负例没被拦住，通常是 `firstFrame/lastFrame` 的 `required/forbidden` 写软了。

## 二、用 `graph.query` 复现，不要靠猜

按顺序查三处，每次只查一个：

1. **生成节点**：`{"action":"graph.query","query":{"node":{"class_type":"KSampler"}}}`
   - 看它的 `scalars` 里 `steps` / `cfg` / `sampler_name` 的实际值。
   - 看 `class_type` 是否与你在 profile 里写的完全一致（大小写、前缀）。
2. **分辨率权威节点**：查事实清单 `resolutionAuthority.id` 指向的那个节点。
   - 看它的 `writable` 里到底有哪些键是这个输入真的接受的。
   - 如果 `writable` 为空 → 这个节点不接受写入，必须换权威节点（见 `resolution.md`）。
3. **槽位消费端**：查 autogrow 组所在节点。
   - 看 `groupKeys` 的实际键名（`ref_image_0` 还是 `image1`），`startAt` 必须与它一致。

**每次查询只改一处，再重跑矩阵。** 一次改三处会让「哪个改动起了作用」无法归因。

## 三、按失败形态定位（不重复码表）

| 现象 | 先看 | 常见原因 |
|---|---|---|
| 所有格都 `MODE_UNSUPPORTED` | 生成节点的输入里有没有 `first_frame` / `last_frame` | `modes` 与 `requirements` 键集合不一致；`requirements` 少写了一个模式 |
| 只有某个档位失败 | `resolutionTiers` 里该档位的 `writes` | 该档位缺 `literal`，或 `source` 指向的键不存在 |
| 只有某个画幅失败 | 权威节点是否支持该画幅 | 凭空造了图里没有的 `aspect_ratio` 值 |
| 时长探针（`min` / `min+step` / `min*10`）失败 | `duration.minSec/maxSec/stepSec` | 把「帧」当「秒」；或给了 `allowedSec` 但没覆盖 `minSec` |
| 负例（不提供首帧）没被拒 | `firstFrame` 是否写成 `required` | 写成了 `optional`，负例因此「通过」 |
| 全部格 `HUB_STARVED` | 该节点的媒体输出有没有下游消费 | 媒体输出没人用 → 参数化 hub，不该要求素材；下游只有 optional 帧 → 也不该报 |
| 全部格「没有可写的首帧/尾帧输入」 | 能力报告的帧槽与上游可写键 | 上游是 hub 时 target 要写 `ref_image_i`，不是模型 `first_frame` |
| 提示词标号越界 | `refImages.max` 与 `prompt.tagImages` | 标号上限小于参考图上限 |
| 输出找不到 | `output.keys` / `extensions` | 保存节点的输出键名与声明不一致 |

## 四、两次法则

同一个错误码连续出现两次，**说明你上一次的修改没有触及真正原因**。此时：

1. 停止改同一个字段。
2. 回到第一节，重新读失败格的三个维度——多半是你一直看错了哪一维。
3. 如果仍然无解，用 `ask_user` 问一个具体问题（例如「这张图在 ComfyUI 里手动跑时，分辨率是在哪个节点上设的？」），不要继续盲改。

## 五、什么时候允许「只保证能提交」

矩阵全绿是提交的前提，不是终点。如果某维度确实无法从图里确定（例如图里没有画幅控件，画幅由上游拼接决定）：

- 不要编造一档；
- 在 `warnings` 里写清「画幅由上游 X 决定，本 profile 只声明 16:9」；
- 让矩阵只覆盖你真正声明的组合。

「声明得少但都真」远好于「声明得全但有一半是猜的」——后者会在用户第一次切到那个组合时炸掉，而现场没有任何线索。
