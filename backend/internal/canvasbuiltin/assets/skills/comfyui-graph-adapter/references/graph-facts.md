# 事实清单怎么读

宿主给你的第一段是**事实清单**。它只写「图里能直接读出来什么」，不写结论。
本文件按段落顺序解释每一段的意思，以及哪些东西它**不会**告诉你。

## 头部

```
节点 32（可识别 29，不透明 3）
```

总数 = 可识别 + 不透明。不透明的那几个没有 `class_type`，见下文。

## `## 节点清单（class_type ×数量 · 标题）`

```
- LoadImage ×9 · "加载图像"，"加载图像"，"加载图像" …共 9（标题重名）
- ResolutionSelector ×1 · "Resolution Selector (Size)"
```

格式：`class_type ×数量 · 前 3 个标题`。

- 数量 > 1 且标题都一样 → 标「（标题重名）」，这时**不能用 title 指代**：
  首尾帧用 `linkOf`，其余用 `{class_type, ordinal}`。
- 数量 = 1 → 直接用 `{"title": "..."}`。
- 只有前 3 个标题，第 4 个往后要 `graph.query` 查。
- **这里不列每个节点的输入**。要看某个节点有哪些键：

```json
{"action":"graph.query","query":{"node":{"title":"MiniMax H3 参考生成视频"}}}
```

## `## 不透明节点（导出时丢了 class_type，不可作为绑定目标）`

```
- 节点 142 · 标题 "无标题" · 来源 reservedvram
```

ComfyUI 导出 API 格式时，某些自定义节点（`reservedvram`、`comfyui-kjnodes`、
`comfyui-videohelpersuite` 的包装节点）**会丢掉 `class_type`**。这类节点：

- 不是图的错误，可以正常导入；
- 但它的**输入键名不可信**（导出时可能也丢了）；
- 所以**不能**作为绑定的 `target` / `source`，也不能当槽位消费端；
- 如果它是产物节点，产物键名也拿不到 → `keys` 留空，`warnings` 标注。

## `## 重名标题`

```
- "加载图像" ×9（节点 154/155/156/159/160/162/163/164/165）→ 只能靠连线区分
```

标题一样、`class_type` 一样，JSON 里没有字段能区分它们。唯一可靠的区别是**连线**。
所以首帧/尾帧的 `source` 用 `linkOf`，**不要**用 `ordinal`——用户重存一次图，顺序就可能变。

## `## 生成节点（控制面原点）`

```
- 节点 3950 MiniMaxH3ReferenceToVideo · "MiniMax H3 参考生成视频"
    prompt ← 节点 3892（ZealmanH3PickReferenceMedia）
    width ← 节点 3892（ZealmanH3PickReferenceMedia） · height ← 节点 3892（…）
    length ← 节点 3892（ZealmanH3PickReferenceMedia）
    autogrow 组 ref_images、ref_videos、ref_audios
```

这段是**结论级事实**：宿主已经按「prompt + (length | width+height)」选出了生成节点。
每行的 `← 节点 N` 就是控制面的上游，`字面量 X` 表示该项在图上就是写死的值。

看到「prompt / width / height / length 全部来自同一个节点」，说明那张图有**参数汇聚节点**：
四条绑定都写到那个汇聚节点的**同名键**上（`prompt` / `seconds` / `aspect_ratio`+`megapixels`），
不要写到生成节点上。

## 模式：不在结构文本里

结构报告**不再**输出「模式线索」。模式只有一个结论：`derive` 写进 profile 的 `modes`。

原因：结构报告与 `derive` 各判一次时，同一张图会得到两个模式（U07 曾经是
`text_only` 与 `multi_ref` 打架），导入与提交各用一份，谁也不知道哪个对。

## `## 时长落点`

```
- 模型节点 3950 MiniMaxH3ReferenceToVideo.length ← 3892 ZealmanH3PickReferenceMedia
- 唯一可写点 3892 ZealmanH3PickReferenceMedia.seconds = 15（秒）→ transform=identity（写秒）
```

三行含义：

| 行 | 含义 |
|---|---|
| `模型节点 … .length ← …` | 时长输入连到谁；`（length 直接写字面量）` 表示没有上游 |
| `唯一可写点 N class.key = 值（秒/帧）` | **该写这里**，以及写秒还是写帧决定 `transform` |
| `没有找到可写点` | 不要猜，写进 `issues` 说明卡在哪 |

`via` 是公式节点时会带表达式原文（如 `「max(5, round(a * 24)) + …」`），
`notes` 会写 `帧数公式 fps=24 step=17 base=5`——`frames_from_sec` 的三个参数就从这里取。

## `## 分辨率落点`

```
- 权威节点 3892 ZealmanH3PickReferenceMedia "ZealmanH3素材选择"｜方言 megapixels｜当前 1504×832（measured）
    aspect_ratio 原样值 "16:9 (Widescreen)"（归一见下）
    可写常量 aspect_ratio（aspect）= "16:9 (Widescreen)"，megapixels（megapixels）= 1.2，multiple（multiple）= 32
    被模型 width/height 直接消费 → 它就是档位权威
    排除 节点 119 ImageScaleToTotalPixels：预处理缩放：有 megapixels 但没有 aspect_ratio，不决定成片画幅
```

- **权威节点**：唯一决定成片画幅的那个节点。`方言` 有四种（`megapixels` / `widthHeight` /
  `gatedWidthHeight` / `literal`），决定你写几条 `writes`——见 `control-surfaces.md`。
- `aspect_ratio 原样值` 是**写回值**；`归一见下` 的归一画幅（`16:9`）只是档位标签。
- `可写常量` 每一项给 `键（角色）= 当前值`。角色是 `aspect` / `megapixels` / `width` / `height` /
  `gate`（闸门 combo）/ `multiple`。`连线/读不到` 表示该项不是字面量，不能直接写。
- `排除` 是被排除的候选与原因。出现「两个节点都喂 width/height」这种反常结构时要 `ask_user`。

## `图内分辨率：短边 …，最近档位 …，画幅 …`

一行摘要。**只作参考**：产品的三档锚点是固定的（`0.4 / 0.98 / 2.0`），
图内当前值不影响档位生成。若图内短边不落在 480/768/1080，别把那个值硬塞进标准档名。

## `## 提示词候选`

```
- 节点 151 PrimitiveStringMultiline.value · "Input Text (Prompt)" · 值 "6:9，10秒..."
    写入到 153.MiniMaxH3ReferenceToVideo.prompt
```

第二行是关键：**谁在收这个提示词**。`source.input` 是 `value`（151 上的真实键名），
`target.input` 才是 `prompt`。

## `## fps 候选`

```
- 节点 141 PrimitiveInt.value = 24
```

只在图里有独立整数原语且键名像 fps 时出现。没有这段时 fps 从公式文本里读
（`round(a * 24)` 的 24）。两者都没有 → `ask_user`，不要写默认值。

## `公式 <id>：<表达式>`

```
公式 150：max(5, round(a * 24)) + (5 - (max(5, round(a * 24)) % 17)) % 17
  变量 a=10@143；求值 0.1s→5 1s→22 2s→39 3s→73 5s→124 8s→192 10s→243 15s→362
  结果写入 153.MiniMaxH3ReferenceToVideo.length
```

- `a=10@143`：变量 `a` 当前值 10，来自节点 143 → **这才是你要写的地方**。
- 求值表是宿主用真实公式算的，直接引用，不要自己心算。
- `结果写入 …length` 说明 `length` 收的是**帧**。

## `## 分辨率选择器（megapixels 方言的节点，供对照）`

```
- 节点 133 "Resolution Selector (Size)" aspect="16:9 (Widescreen)" megapixels=0.4 multiple=32 → 864×480（measured）
    输出到 153.MiniMaxH3ReferenceToVideo.width
```

这是「所有看起来像分辨率选择器的节点」，**不一定都是权威**。权威只看 `## 分辨率落点`。
`measured` 表示这台机器实测过，`derived` 表示按面积推导（界面会标「推断」）。

## `## 加载器候选（槽位 produce.kind=link 时用）`

```
- 节点 154 LoadImage · 文件参数 "image"
- 节点 166 LoadAudio · 文件参数 "audio"
```

`文件参数` 是该节点上**真实存在**的文件名输入键，`produce.kind: "link"` 的 `loader.input`
就填它，`inputSource: "graph"`。写「读不到（不许猜）」的 → `input: null` +
`inputSource: "unknown"`，让编译期报 `LOADER_INPUT_UNKNOWN`。

## `产物节点 <id>：…`

```
产物节点 145：SaveVideo · format="video/h264-mp4" → 扩展名 "mp4"
产物节点 149：不透明（comfyui-videohelpersuite），接收 images+audio → 产物键名未知，按扩展名扫
产物节点 96：SaveVideo · 图内没有可用的 format 事实，扩展名需按类别默认或真机确认
```

`format` 是 mime 形式才能取扩展名（取末段）。不透明产物只告诉你「它同时收 images 和 audio」，
键名拿不到 → `keys` 留空。详见 `output.md`。

## `## 槽位 …`

```
## 槽位（已由宿主从图里算出；baseline.profile.slots 可直接用，不要从零重写）
- ref_images：消费端 MiniMaxH3ReferenceToVideo(9) / 生产端 ZealmanH3PickReferenceMedia(22)(9) → 有效 9
    消费端关键值 seconds=15，aspect_ratio="16:9 (Widescreen)"，megapixels=1.2
    生产端节点 3892 ZealmanH3PickReferenceMedia：hub 文件名载体，键 ref_image_0,…,ref_audio_2；
      produce = { kind:"hub", node:{title:"ZealmanH3素材选择"}, carrier:"filename",
                  inputPattern:"ref_image_{i}", inputStartAt:0 }
- ref_audios：消费端 MiniMaxH3ReferenceToVideo(3) / 生产端 ...(3) → 有效 3
    produce = { kind:"hub", ..., carrier:"filename", inputPattern:"ref_audio_{i}", inputStartAt:0 }
- ref_videos：本产品不支持该素材类型，**忽略**，不要声明模式/槽位
```

- 消费端括号里是消费端键数；生产端括号里依次是节点键数 / **同组有效键数**；
- **有效 = min(两侧)**，写进 `requirements.<mode>.refImages.max`（音频同理）；
- `produce` 行是宿主给出的**完整写入形态**，优先照抄；
- `文件参数 无` 对 hub 文件名载体是**正常的**：文件名直接写在 `ref_image_0` 这类键上，
  不是 loader，不需要 `loader.input`；
- 如果 facts 给的是 `hub 连线载体`，才需要 `carrier:"link"` + `loader`；
- `ref_videos` 一律忽略——标准接口没有视频槽，不要为它建槽或声明模式。

## `注意：…`

每条都是宿主发现的可疑点（容量按快照推断、键基未确认、object_info 缺失等）。
**与你写的 `warnings` 不是一回事**：这里是宿主的观察，你那边写「我没确认什么」。

## 事实清单里没有的东西

| 你需要的 | 有吗 | 怎么办 |
|---|---|---|
| 某节点的全部输入键 | ✗ | `graph.query` |
| 某节点某项的具体连线目标 | ✗ | `graph.query` |
| `aspect_ratio` 的完整选项列表（其他画幅） | ✗ | 只能用图内出现过的那个值；其他画幅要 `ask_user` |
| 产物键名（产物节点不透明） | ✗ | `keys` 留空 + `warnings` |
| 显存能支持多久 | ✗ | 不设上限，`maxSec: null` |
