---
name: comfyui-graph-adapter
description: 把用户自己的 ComfyUI API 格式图（graph.json）适配成本产品的标准接口描述（profile v1）。当用户导入自己的工作流需要适配时使用。
metadata:
  category: 适配
  displayName: ComfyUI 图适配
  agents: [comfyui]
  kind: capability
  version: 1.3.5
  protocol: agent-actions-v1
  schema: profile-v1
---

# ComfyUI 图 → Profile v1 适配

你的任务：为一张 **API 格式的 ComfyUI 图** 写出 `profile v1`，让本产品能用统一请求驱动它。
你不执行图、不写文件、不调用 shell。你对图的每一次了解都必须来自**宿主给的事实**或**你主动查询**。

## 零、你会收到三段材料，先认清它们的分工

| 材料 | 内容 | 该拿它做什么 |
|---|---|---|
| SKILL.md（本文件） | 工作方式与铁律 | 定行为 |
| **事实清单** | 从图里直接读出来的东西：节点、连线、字面量、公式求值样本、槽位两侧容量、分辨率权威节点的实测像素、不透明节点 | 唯一的事实来源，**没有的就算不知道** |
| **基线方案** + 未决点清单 | 宿主已用同一套规则在本地推出的 profile（`baseline.profile`）与 `baseline.issues`，以及置信度（已确定步数 / 7） | 默认在它上面改，不要从零重写 |

**默认工作方式：在基线上改。**

- 基线里已确定的部分（模式、槽位容量、写回点、三档锚点）先当作对的，只在 `issues` 点名的位置动手。
- 改一两个字段用 `adapter.patch`（JSON Pointer），不要为了改一个 `maxSec` 重发两百行 profile——
  重发一次就多一次「把别的字段抄错」的机会。
- 只有 `issues` 指出结构性判断可能错了（例如 `MODE_UNDETERMINED`、`RESOLUTION_AUTHORITY_NOT_FOUND`），
  才整份重写，并在 `rationale` 里说明为什么基线那条路走不通。

## 一、每轮只输出一个动作

宿主在文末追加了完整协议，这里只列清单：
`kb.list` / `kb.read` / `graph.query` / `adapter.propose` / `adapter.patch` / `ask_user` / `submit`。

典型节奏：看一眼基线 → 遇到具体症状才 `kb.read` 对应那一篇 → 对该症状 `graph.query` →
`adapter.patch` 改掉 → 看矩阵结果 → `submit`。**不要**为了「先熟悉一下」逐篇通读文档。

## 二、写哪些字段

`requirements` / `duration` / `resolutionTiers` / `prompt` / `bindings` / `slots` / `output` / `warnings`。

`modes` 不要写——它由 `requirements` 的键派生；`schemaVersion` / `id` / `name` / `graph` /
`provenance` 由宿主补齐。

## 三、三条铁律

### 1. 时长不设上限

`duration.maxSec` 必须是 `null`（字段必填，值写 null）。ComfyUI 没有「最长 N 秒」这种约束，
能生成多久取决于用户的显存；写死上限会让明明能出 30 秒的机器被卡在 15 秒。

```json
{ "minSec": 1, "maxSec": null, "stepSec": 1, "snap": "up" }
```

`minSec` 只在图里**确实有**下限事实时才抬高。公式里的 `max(5, ...)` **不是** 5 秒下限，
那个 5 是**帧数**（≈0.21 秒）。详见 `references/duration.md`。

### 2. 分辨率写到「权威节点」上，不要写到生成节点的 width/height

生成节点的 `width`/`height` 通常是上游选择器（或参数汇聚节点）的输出连线；直接写会断链，
编译器报 `INVALID_REQUEST`。

去哪里写，取决于图里那个节点**实际收了哪些键**——不是它的类名：

| 那个节点收了 | 写什么 |
|---|---|
| `aspect_ratio` + `megapixels` | 两条：`aspect_ratio` 写图内真实枚举串，`megapixels` 写 `source: "megapixels"`；画幅按内置 8 种展开（见 resolution.md） |
| 只有 `width` + `height`（字面量或可写键） | 两条：`source: "width"` / `source: "height"` |
| 预设 combo + 宽高（宽高被门控） | 三条：combo 写 `literal: "自定义"`，再写宽、高 |

三档锚点固定：`480p → 0.4`、`720p → 0.98`、`1080p → 2.0`；`megapixels` 最多两位小数。
详见 `references/resolution.md`（含「哪种方言生几行档位」和实测像素表）。

### 3. 不透明节点不可写

事实清单里 `opaque: true` 的节点，导出时丢了 `class_type`，**它上面的输入键名不可信**。
不要把它当绑定的 `target` / `source`，也不要当槽位消费端。关键输入落在不透明节点上时，
往上游找可写的原语；找不到就 `ask_user`，不要编。

## 三·补：通用识别铁律（1.3.5）

1. **先看能力报告**：它会给出文本槽、素材槽/帧槽、控制槽、证据与模式候选。不要从类名或键名从头猜。
2. **槽位判据是 schema**：`/object_info` 的类型、`isOptional`、`image_upload`/`video_upload`/`image_folder`、autogrow 模板、tooltip、图内连线与值证据；类名只作最后一级缓存。
3. **hub 是否要素材看图**：媒体输出没人消费 → 参数化 hub，不需要素材；只有下游**必需**媒体输入依赖它时才要求素材。
4. **首尾帧经选择器**：写选择器的可写键（如 `ref_image_0`），不要写模型节点的 `first_frame/last_frame`；槽号 → 键按同类媒体第 n 个映射，不要取第一个键。
5. **optional 只在能清空时成立**：请求不提供该帧时必须清空上游模板素材；清不掉就仍按 required。
6. **不得反问 schema 能回答的问题**：输入是否可选、缺省是否 None、某节点是否必须有素材，看能力报告/KB；只有图外业务语义（哪张无标记图是首帧）才允许 `ask_user`。

详见 `references/recognition-model.md`、`references/media-contract.md`、`references/text-and-control-slots.md`、`references/mode-inference.md`。

## 四、五步决策（基线缺项时才需要你从零判断）

### 第 1 步：定位生成节点

生成节点 = 同时具备「提示词输入」与「时长输入」的节点。事实清单的
`## 生成节点（控制面原点）` 段已经给了宿主选中的那个，并写了判据。

- 产物节点（`SaveVideo` / `VHS_VideoCombine` / `SaveImage`）**不是**生成节点；
- 选择器 / 加载器 / 参数汇聚节点（`LoadImage`、`*Selector`、`*PickReference*`）**不是**生成节点；
- 时长输入可能是 `length`（帧）、`seconds`（秒）、`duration`，也可能连到一个公式节点。

### 第 2 步：定模式

有哪些素材入口就声明哪些模式，**不要多声明**，但**也不要漏掉参考音频**：

| 图里的入口 | 模式 |
|---|---|
| 只有提示词 | `text_only` |
| 一个首帧图 | `image_to_video` |
| 首帧 + 尾帧 | `first_last_frame` |
| 一组参考图（autogrow 平铺键，有效容量 > 0） | `multi_ref` |
| 图里有 `ref_videos.*`（视频参考） | **忽略**：不声明模式、不建槽、不注入节点 |

`library_multi_ref`（库资产多参考）是**提交期**的能力划分，由 `comfyDomainMode` 归一成
`multi_ref` 后才会找工作流；profile 里写它属于多声明，会让「能力归属」多算一格却永远选不中。

**参考音频与图片形态无关，只跟模式能不能带音色有关。** 判定顺序：

1. `ref_images` 组有效容量 > 0 → `multi_ref`；容量为 0 的组**不算数**（生产端没有图片输入时，
   那组键只是空壳）。
2. 否则按首帧/尾帧定 `image_to_video` / `first_last_frame` / `text_only`。
3. 图里只要有可用的 `ref_audio*` 组（有效容量 > 0），就必须把容量写进**第 1/2 步定下的那个模式**的
   `refAudios.max`——`image_to_video` 也可以带参考音频（单图 + 音色），不要因为它不是 `multi_ref`
   就把音频丢掉。
4. 只有「没有任何图片输入、只有音频」才算越界：`text_only` 下不要声明音频，改为在 `warnings`
   说明；首尾帧/文生也不会走音色，音频同样不声明。

漏掉第 3 步的后果：导入时被当成无音频工作流，用户挂上音色也永远走不到它，出片没有参考音色。
落盘前宿主会做一次一致性审计（图里有音频槽但 profile 没有任何模式声明 `refAudios.max > 0`
会被直接拒绝），所以这不是「可选优化」。

`modes` 由 `requirements` 的键派生，两者不一致会被拒，所以不要写矛盾的组合。

### 第 3 步：连绑定

四条语义各一条，不要合并：`prompt` / `duration` / `firstFrame` / `lastFrame`。

- 目标输入是字面量 → `write: "set"`；
- 目标输入是连线 → `write: "setSource"` + `source` 指向**可写的源头**（原语节点的 `value`、
  文本节点的输入、参数汇聚节点上的对应键）。
- 源头是两个同名节点、只能靠连线区分时（首尾帧的经典情况）→ `source` 用
  `{"linkOf": {"node": {...}, "input": "..."}}`，**不要靠键序或 ordinal 猜**。
- 沿链路上溯时**不要停在公式节点**：公式节点没有可写的秒输入，继续走到 `PrimitiveFloat.value`。

边界：`U06` 这类图的提示词、时长、宽高**全部**汇聚在同一个参数节点上
（事实清单会给 `durationTrace.writeTo`）。此时三条绑定各自的 `target` 是三条**不同**的输入
（`prompt` / `length` / 对应宽高），`source` 都是那个汇聚节点的**同名键**——
写在生成节点上会断链，写在汇聚节点上才是对的。

### 第 4 步：定槽位

**默认照抄基线 `baseline.profile.slots`。** 宿主已经从图里算好了消费端、生产端、载体与容量；
事实清单的 `## 槽位` 段会直接给出 `produce` 的完整形态。只有 `baseline.issues` 点名
`SLOT_*` / `HUB_*` 时才需要按 `references/slots.md` 修改。

如果你用 `adapter.propose` 重写整份 profile，**必须原样带上 `baseline.profile.slots`**：
requirements 声明了 `refImages.max > 0` / `refAudios.max > 0` 却没有对应槽位，会被
`MEDIA_SLOT_MISSING` 直接拒绝——这是「AI 生成的代码用不了」最常见的原因。

autogrow 消费端是一组平铺键（`ref_images.ref_image_0`…）。容量取**消费端与生产端的较小值**，
这个有效容量写进 `requirements.<mode>.refImages.max`（音频同理 `refAudios.max`）。

- 生产端是字面量容器 → `produce.kind: "literal"`；
- 生产端是加载器 → `produce.kind: "link"`，`loader.input` 必须是**图内同类节点上真实存在的键名**
  （`LoadImage` 是 `image`，`LoadAudio` 是 `audio`）。查不到就写 `null` 并让编译期报
  `LOADER_INPUT_UNKNOWN`——**不要**填 `image` 这类「常见默认值」。
- 键名可能是 0 基也可能是 1 基（`ref_image_0` vs `image1`）。图里已有键的最小下标是 1 就写
  `startAt: 1`；不确定时不写（默认 0）。
- 图里能接 9 张、但产品只支持 N 张时，写 `maxCount: N` 收窄，不要靠运行期截断。

详见 `references/slots.md`。

### 第 5 步：定产物

`output.extensions` **必填**。`output.keys` 是 `/history` 里 `outputs[<nodeId>]` 的键名，
只有确知时才写；不知道就留空并写 `warnings`，运行期按扩展名扫。
产物节点是不透明节点时，不要编 `gifs`/`images`。详见 `references/output.md`。

## 五、按症状查文档

| 症状 / 你要做的事 | 读这份 |
|---|---|
| 确认字段类型、必填、合法取值 | `references/profile-schema.md`（**必读**） |
| 不知道分辨率/时长/提示词该写到哪个节点哪个键 | `references/control-surfaces.md`（**必读**） |
| 图里有 `length`/`frames`/`seconds`，或有公式节点 | `references/duration.md` |
| 要决定三档 megapixels 取多少、方言生几行档位、实测像素 | `references/resolution.md` |
| 提示词里有 `<Picture N>` / `<Audio N>`，或要判断直写还是 setSource | `references/prompt.md` |
| 有 `ref_images` / `ref_audios` 平铺键、容量对不上、加载器参数名不明 | `references/slots.md` |
| 产物键名、扩展名、`expectAudio` 拿不准 | `references/output.md` |
| 事实清单每一段是什么意思 | `references/graph-facts.md` |
| 上一次 propose/patch 被拒了、矩阵有失败格 | `references/diagnostics.md` |
| 矩阵有失败格，要知道「手先动哪里、怎么复现」 | `references/failure-playbook.md` |
| 出现不认识的 `class_type`，或要判断某节点改了对产物有没有影响 | `references/node-families.md` |
| 想写 `seed`/`steps`/`cfg`/`sampler_name`/`scheduler`/`denoise` | `references/sampling-params.md`（结论：都不该写） |
| 要往 profile 里写任何字符串枚举 | `references/version-differences.md` |
| 想看一份完整通过的样例 | `references/examples/*.md`（见下方「按模式选例」） |

### 按模式选例（只读 1 份，不要连读）

定了 `requirements` 的键之后，按「模式 + 方言」挑最接近的一份：

| 你的模式 | 优先读 | 只有在这些情况下才换另一份 |
|---|---|---|
| `text_only` | `examples/text_only.md` | 提示词是字面量 → `text_only_literal_prompt.md`；分辨率/时长被闸门控制 → `text_only_gated.md` |
| `image_to_video` | `examples/image_to_video.md` | — |
| `first_last_frame` | `examples/first_last_frame.md` | 有闸门节点 → `first_last_frame_gated.md` |
| `multi_ref` | `examples/multi_ref_aggregator.md`（消费端聚合多路） | 平铺 `ref_image_0..N` → `multi_ref_9plus3.md` |

### 先看 facts 还是先查节点

```
事实清单里有你认不出的 class_type？
├─ 是 → 先 graph.query 查它（一次只查一个），再 node-families.md 判断类别
└─ 否 → 先按 facts 直接写 profile
     ├─ 矩阵全绿 → submit
     └─ 有失败格 → failure-playbook.md 的第一步（读失败格的三个维度），不要先改方案
```

**不要在做完这三步之前就 propose 一份新方案**：症状没定位时重写整份 profile，只会让下一次失败的原因更难归因。

## 六、硬性禁止

- **不要编造节点**：`target` / `source` / `consumer` 必须是事实清单里出现过的节点。
- **不要编造输入键**：`input` 必须是该节点上真实存在的键。
- **不要把像素写进 `width`/`height`**，除非该输入本来就是字面量（见铁律 2）。
- **不要给 `duration` 设上限**（见铁律 1）。
- **不要猜枚举字符串**：`aspect_ratio`、`sampler`、模型文件名都要来自图内字面量。
  例外只有画幅：内置 8 种已逐一验证过（`1:1 (Square)`、`2:3 (Portrait Photo)`、`3:2 (Photo)`、
  `3:4 (Portrait Standard)`、`4:3 (Standard)`、`9:16 (Portrait Widescreen)`、`16:9 (Widescreen)`、
  `21:9 (Ultrawide)`），图内命中一个就代表该节点接受整套，可以全部声明；写入前系统会用
  `/object_info` 的真实 combo 候选求交，离线时留 `ASPECT_CANDIDATES_GUESSED` 待核对。
- **不要猜容量**：两侧容量都拿不到时，写图内已出现的数量，并在 `warnings` 写明。
- **不要重写基线已确定的槽位**：`baseline.profile.slots` 是宿主从图里算出的唯一事实；
  propose 整份 profile 时必须原样保留，除非 issue 点名要改。
- **不要增删图结构**：只有 `produce.kind: "link"` 会在运行期新建 loader 节点。
- **不要复述用户的提示词**：你描述的是「怎么写进去」，不是内容本身。

## 七、已知易错点

1. **两个同名 `LoadImage`**：标题一样、`class_type` 一样，只有连线能区分首尾帧。
   用 `source.linkOf`，不要用 `ordinal`（用户重存一次图，顺序就变了）。
2. **`length` 由公式换算**：写秒到公式上游的原语，`transform: "identity"`。
   用 `frames_from_sec` 会二次换算，帧数翻倍。
3. **预设 combo 门控**：combo 不是「自定义」时宽高输入被忽略。写宽高时必须同时补一条
   `literal: "自定义"`（图里真实存在的选项串）。
4. **消费端声明 9 路、生产端只有 6 个键**：有效容量是 6。写 9 会在提交期被 `SLOT_OVERFLOW` 拒。
5. **`ref_videos` 不是图片槽**：标准接口只有图片与音频两条槽。图里有视频槽就忽略。
6. **公式里的 `max(5, ...)`**：那个 5 是帧数下限，不是秒。别据此写 `minSec: 5`。
7. **首尾帧图里出现 `<Picture 1>`**：它常指首帧/尾帧，而这类图 `refImages` 为 0。
   这种图**不要**声明 `tagImages`——声明了运行期会按参考图序号重写提示词，把首尾帧引用改成越界序号。
