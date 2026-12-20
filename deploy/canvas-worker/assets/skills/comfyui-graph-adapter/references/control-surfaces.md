# 控制面：把请求写到哪里

这张图里，**请求的三个值（提示词、时长、分辨率）分别写进哪个节点的哪个键**，由「生成节点的输入连到了谁」决定。
本文件只讲怎么判断，写什么值看 `duration.md` / `resolution.md` / `prompt.md`。

## 一、先找生成节点

生成节点 = 同时有「提示词输入」与「时长输入」的节点。

```
有 prompt 键，且有 length / num_frames / frames / seconds / duration 之一
```

排除：产物节点（`SaveVideo` / `VHS_VideoCombine` / `SaveImage`）、加载器（`LoadImage` /
`LoadAudio`）、选择器（`*Selector` / `*Preset` / `*PickReference*`）。

`U06` 这类图最容易认错：`ZealmanH3PickReferenceMedia`（素材选择）同时收 `prompt` / `seconds` /
`aspect_ratio` / `megapixels` / `ref_image_0..5`，看起来非常像生成节点；真正的生成节点是它下游那个
（收 `prompt` + `length`）。判据只有一条：**谁收 `length`（帧数）或 `width`+`height`**。

## 二、四种控制面方言

只看**节点实际收了哪些键**，不看类名。同一类名在不同版本里键名会变。

### 方言 A：aspect_ratio + megapixels

```
节点 accepted: aspect_ratio(combo) + megapixels(number) [+ multiple]
生成节点的 width/height 连到它
```

- 写两条：`aspect_ratio` → 图内**完整**枚举串（含括号说明）；`megapixels` → `source: "megapixels"`。
- 三档锚点 `0.4 / 0.98 / 2.0`，每种画幅各一行，共 3 行。
- 图内当前 `megapixels` 是多少**不重要**（那只影响用户打开图时看到的默认值）。

例：`ResolutionSelector`（键 `aspect_ratio` / `megapixels` / `multiple`）、
`ZealmanH3PickReferenceMedia`（同键，但它同时是 `seconds` 的落点）。

### 方言 B：width + height 直接可写

```
节点 accepted: width(number) + height(number)，且这两项在图上就是字面量（不是连线）
生成节点的 width/height 连到它（或它自己就是生成节点）
```

- 写两条：`source: "width"` / `source: "height"`。
- 档位行数：`3 档 × 3 画幅 = 9 行`（`16:9` / `9:16` / `1:1` 各一套）。
- **没有画幅枚举可写**时不要声明 `aspect` 之外的承诺：`aspect` 只是产品侧的标签，
  实际画幅由写入的像素决定。

### 方言 C：门控 combo + 宽高（中文键常见）

```
节点 accepted: 预设分辨率(combo) + 自定义宽 + 自定义高 [+ 缩放倍数]
```

- 关键：**combo 不是「自定义」时，宽高输入会被忽略**。所以必须三条一起写：
  1. `预设分辨率` → `literal: "自定义"`（写图里真实存在的那个选项串，别翻译）
  2. `自定义宽` → `source: "width"`
  3. `自定义高` → `source: "height"`
- 档位行数：`3 档 × 3 画幅 = 9 行`。
- 键名可能不是中文（`preset` / `custom_width`），但**结构不变**：先放开闸门，再写宽高。
  闸门键怎么认：它的值是 combo，且它的某个选项等于「自定义」/`custom`，或者它当前值让宽高失效。

### 方言 D：宽高就写在模型节点上（literal）

```
生成节点的 width/height 本身是数字字面量（不是连线）
也没有任何上游节点在决定画幅
```

事实清单里这一段长这样：

```
- 模型节点 153 MiniMaxH3ReferenceToVideo 自己写死宽高｜方言 literal｜当前 1024×576（measured）
    可写常量 width（width）= 1024，height（height）= 576
    被模型 width/height 直接消费 → 它就是档位权威
```

- 写两条：`width` / `height` 都写**字面量像素**（`literal: 864` / `literal: 480`），
  因为这里没有 `megapixels` 键可以写，也没有 `source` 可指。
- 档位行数：`3 档 × 3 画幅 = 9 行`（同 B / C）。
- 文件名里的 `megapixels` 字段仍要填（界面显示用），但 `writes` 里出现的是像素。

**这条最容易写成不存在的键**：`可写常量` 里只列出该节点上**真的存在**的键。
如果只有 `width` 没有 `height`（或两个都没有），说明这张图**没有地方写清楚度**——
这时**不要**自己补 `width`/`height` 到节点上：离线编译矩阵查不出来（没有 `/object_info`），
提交时会被 ComfyUI 的 `node_errors` 整单拒收。正确做法是把缺口写进 `issues`
（`宿主已报 RESOLUTION_WRITABLE_MISSING` 时直接沿用，别自己造档位）。

## 三、时长落点

四种情况，按图里的实际链路判断：

| 生成节点的时长输入 | 链路 | 写哪里 | transform |
|---|---|---|---|
| `length`（帧）字面量 | 无 | 生成节点 `length`，`write: "set"` | `frames_from_sec`（fps/step/base 必填） |
| `length` ← 公式节点 ← 原语 | 公式 | 原语节点的秒输入，`write: "setSource"` | `identity`（公式自己换算） |
| `length` ← 参数汇聚节点（同时收 `seconds`） | 汇聚 | 汇聚节点的 `seconds`，`write: "setSource"` | `identity` |
| `seconds` / `duration` 可写 | 无 | 该键，`write: "set"` 或 `setSource` | `identity` |

**不要停在公式节点上**：`ComfyMathExpression` 没有可写的秒输入，写它等于把公式改成常数。
**不要绑到 fps 常量上**：值 24 的 `PrimitiveInt` 是 fps，不是时长。

事实清单的 `## 时长落点` 段已给 `via`（经过哪个节点）、`writeTo`（该写哪个节点哪个键）、
`formula`（fps/step/base）。`writeTo` 为空时才需要你从链路自己找。

## 四、提示词落点

| 生成节点的 `prompt` 当前值 | 写哪里 |
|---|---|
| 字符串字面量 | 生成节点 `prompt`，`write: "set"` |
| 连线 → 文本节点 | 文本节点上存文本的键（`value` / `text` / `string`），`write: "setSource"` |
| 连线 → 参数汇聚节点 | 汇聚节点的 `prompt` 键，`write: "setSource"` |

`source.input` 常常**不等于** `target.input`：提示词节点的键可能叫 `value`。以事实清单里给出的
键名为准。

## 五、一份图里出现多个候选时

事实清单的 `resolutionAuthority.excluded` 会列「被排除的候选 + 原因」，例如：

```
{ "id": "119", "classType": "ImageScaleToTotalPixels",
  "reason": "预处理缩放：有 megapixels 但没有 aspect_ratio，不决定成片画幅" }
```

判据：**只有「喂给生成节点 width/height 的那个节点」是权威**。
预缩放、VAE 前的重采样、放大节点都只影响中间张量，不决定成片画幅与请求语义。
若有两个节点都喂 width/height（一个喂宽、一个喂高），说明图结构本身不常规 →
`ask_user` 确认，不要二选一猜。

## 六、反例

```json
// 错：把 megapixels 写到生成节点上（它是连线）
{ "target": { "title": "MiniMax H3 参考生成视频", "input": "width" }, "source": "width" }
```

```json
// 错：只写宽高，没放开预设闸门 —— 宽高被忽略，出片仍是图里原来的分辨率
"writes": [
  { "target": { "title": "📐 Latent预设", "input": "自定义宽" }, "source": "width" },
  { "target": { "title": "📐 Latent预设", "input": "自定义高" }, "source": "height" }
]
```

```json
// 错：把 aspect_ratio 写成归一后的画幅 —— 节点只接受完整枚举串
{ "target": { "title": "分辨率选择器", "input": "aspect_ratio" }, "literal": "16:9" }
```

正确：`"literal": "16:9 (Widescreen)"`（值必须逐字等于图里出现过的那个选项）。

## 七、槽位速查（参考图 / 参考音频）

**默认照抄 `baseline.profile.slots`。** 事实清单的 `## 槽位` 段已经给出 `produce` 的完整形态；
只有 issue 点名 `SLOT_*` / `HUB_*` 时才需要改。

两种 hub 载体，只按事实清单里的 `carrier` 抄，不要按类名猜：

```json
// 文件名载体（如 ZealmanH3PickReferenceMedia：ref_image_0..8 / ref_audio_0..2 是文件名字符串）
"produce": {
  "kind": "hub",
  "node": { "title": "ZealmanH3素材选择" },
  "carrier": "filename",
  "inputPattern": "ref_image_{i}",
  "inputStartAt": 0,
  "inputKeys": ["ref_image_0", "ref_image_1", "ref_image_2"]
}

// 连线载体（hub 上是 image_1..9 / audio_1..3 这类 IMAGE/AUDIO 输入）
"produce": {
  "kind": "hub",
  "node": { "title": "某素材选择器" },
  "carrier": "link",
  "inputPattern": "image_{i}",
  "inputStartAt": 1,
  "loader": { "class_type": "LoadImage", "input": "image", "inputSource": "object_info" }
}
```

- `文件参数 无` 对文件名载体是**正常**的：文件名直接写在 `ref_image_*` 键上，不需要 loader；
- `ref_videos` 不是图片槽：本产品不支持，忽略；
- 如果 propose 重写整份 profile，必须原样带上 `baseline.profile.slots`，否则 requirements
  声明了 `refImages/refAudios.max > 0` 会被 `MEDIA_SLOT_MISSING` 拒绝。
