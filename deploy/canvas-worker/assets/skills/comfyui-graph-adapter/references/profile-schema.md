# profile v1 字段契约

本文件是**权威 schema**。不符合这里的字段会被丢弃或被拒。

## 谁写哪些字段

| 字段 | 谁提供 |
|---|---|
| `schemaVersion` / `id` / `name` / `graph` / `provenance` | **宿主补齐**（图的文件名与 sha256 在打开图时已算好） |
| `requirements` / `duration` / `resolutionTiers` / `prompt` / `bindings` / `slots` / `output` / `warnings` | **你写** |
| `modes` | 不要写，由 `requirements` 的键派生 |

你在 `adapter.propose` 里只给下面这些字段即可；用 `adapter.patch` 时只给要改的那几条路径。

## 顶层

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `requirements` | `{ [Mode]: Requirement }` | 是 | **至少一个模式**，键名是模式的唯一真相源 |
| `duration` | `Duration` | 是 | 见下 |
| `resolutionTiers` | `Tier[]` | 是 | 至少 1 个，最多 36 个 |
| `prompt` | `PromptContract` | 是 | 提示词怎么写进图 |
| `bindings` | `Binding[]` | **否** | 默认 `[]`。省掉不会报错，但**提示词/时长就写不进图**——这不是「可选所以可以不管」，而是「省了就等于没适配」 |
| `slots` | `{ images?, audios? }` | 否 | 参考素材槽位；没有素材入口就不写 |
| `output` | `Output` | 是 | 产物键与扩展名 |
| `warnings` | `string[]` | 否 | 写清「哪里没确认」，给人看 |

`Mode` ∈ `text_only` / `image_to_video` / `first_last_frame` / `multi_ref`

`library_multi_ref` 是提交期概念（库资产多选），在找工作时已被归一成 `multi_ref`，
**不要**写进 profile：写了只会多算一格能力却永远选不中。

## NodeRef

```json
{ "title": "MiniMax H3 参考生成视频" }
{ "class_type": "LoadImage", "ordinal": 2 }
```

- `title` 与图内 `_meta.title` **完全一致**（含 emoji、全角字符、空格）。
- 标题重复时必须用 `class_type + ordinal`，`ordinal` 从 1 开始。
- **永远不要**用节点 id（`"105:104"`）——用户重存图后 id 会变。
- `opaque: true` 的节点不能当 NodeRef（`class_type` 已经丢了）。

## Requirement

```json
{
  "mediaShape": "first_frame",
  "firstFrame": "required",
  "lastFrame": "optional",
  "refImages": { "min": 0, "max": 0 },
  "refAudios": { "min": 0, "max": 0 }
}
```

- 五个字段**全部必填**，少一个就报错。
- `mediaShape` 决定请求填 `firstFrame/lastFrame` 还是 `refImages`，两者互斥：
  - `first_frame` → 用首/尾帧，`refImages.max` 必须为 `0`；
  - `ref_images` → 用参考图，`firstFrame/lastFrame` 必须为 `forbidden`。
- `refImages.max` = 槽位**有效容量**（消费端与生产端取小，再与 `maxCount` 取小）；没有图片槽写 `0`。
- `refImages.min`：参考图模式至少 1（写 0 等于允许「不带图跑一个参考图工作流」）。
- `refAudios.max` = 音频槽**有效容量**（上限 3）。图里有可用音频槽就**必须**写进它实际使用的
  那个模式（`image_to_video` 也可以带音频）；图里没有 audio loader 才对所有模式写 `0`。
  写成 `0` 而图里其实有音频，导入会被一致性审计直接拒绝。

## Duration

```json
{ "minSec": 1, "maxSec": null, "stepSec": 1, "snap": "up" }
```

| 字段 | 必填 | 规则 |
|---|---|---|
| `minSec` | **是** | `> 0` 的数字。只在图里确实有下限事实时才抬高 |
| `maxSec` | **是（可写 null）** | 通常 `null`＝不设上限。字段必须存在，省略即 `BAD_PROFILE` |
| `stepSec` | 否 | `> 0`；与 `allowedSec` 二选一 |
| `snap` | **是** | `"up"`（向上对齐到 `stepSec` 网格）或 `"none"`（必须严格命中） |
| `allowedSec` | 否 | 枚举秒数，如 `[5, 8, 10]`。给了就不要再给 `stepSec` |

公式里的 `max(5, ...)` 是帧不是秒，不要据此抬 `minSec`。详见 `duration.md`。

## Tier

```json
{
  "tier": "720p",
  "aspect": "16:9",
  "megapixels": 0.98,
  "writes": [
    { "target": { "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
    { "target": { "input": "megapixels" }, "source": "megapixels" }
  ]
}
```

| 字段 | 必填 | 规则 |
|---|---|---|
| `tier` | 是 | 标准档名 `480p` / `720p` / `1080p`；图内实测短边不落在这三档时用 `608p` 这类自定义名 |
| `aspect` | 是 | 规范化画幅 `16:9` / `9:16` / `1:1`（标签，不是写回值） |
| `megapixels` | 是 | 最多**两位小数**；三档锚点 `0.4` / `0.98` / `2.0` |
| `writes` | 是 | 至少一条，见下 |
| `pixels` | 否 | **不要写**：由系统按实测表补齐并打 `confidence: measured|derived`。写了且与实测表冲突会被拒 |
| `confidence` | 否 | `measured` / `derived`。默认按实测表判定，不用手写 |

- **档位别贪多**：最多 36 条。每条都会乘进编译矩阵（模式 × 档位 × 时长探针 × 素材探针），
  每一格都要真跑一遍编译器。画幅不是需求就别为 `9:16` / `1:1` 各写一遍。
- 行列关系由**方言**决定（3 行 / 9 行），见 `resolution.md`。
- `writes[]` 三选一：

```json
{ "target": { "input": "megapixels" }, "source": "megapixels" }
{ "target": { "input": "预设分辨率" }, "literal": "自定义" }
{ "target": { "input": "自定义宽" }, "source": "width" }
```

`source` 只能是 `width` / `height` / `aspectRatio` / `megapixels`。
`literal` 只能是 `string | number | boolean`，且字符串必须**逐字等于**图内出现过的选项。

## Binding

```json
{
  "from": "duration",
  "target": { "title": "生成节点", "input": "length" },
  "write": "setSource",
  "source": { "class_type": "PrimitiveFloat", "ordinal": 1, "input": "value" },
  "transform": "identity"
}
```

| 字段 | 必填 | 规则 |
|---|---|---|
| `from` | 是 | `prompt` / `duration` / `firstFrame` / `lastFrame`，**每个只写一条** |
| `target` | 是 | 语义归属的输入（通常是生成节点上的那个键） |
| `write` | 否 | 缺省为 `"setSource"`（此时必须给 `source`）；只想直接改 `target` 的值时必须显式写 `"set"` |
| `source` | `setSource` 时必填 | 见下 |
| `transform` | 否 | 默认 `identity`；白名单 8 个，见下 |
| `args` | 按需 | `frames_from_sec` 必须给 `{fps, step, base}` |

- `write: "set"` 时不要给 `source`。
- **默认优先 `setSource`**：目标输入若是连线，`set` 会覆盖连线，把图里的公式/分支拆掉，
  且与共用同一来源的其它输入不同步（`length` 与 `preview_frames` 常共用一路）。
  这也是它被设为缺省值的原因——省略 `write` 时按 `setSource` 处理，但必须同时给 `source`。
- `transform` 白名单：
  `identity` / `frames_from_sec` / `resolution_size` / `enum_map` / `bool_to_str` /
  `clamp` / `default_if_empty` / `concat_str`
- `frames_from_sec` 的 `fps` / `step` / `base` **三者全必填**，没有默认值：

```json
"transform": "frames_from_sec", "args": { "fps": 24, "step": 17, "base": 5 }
```

### source 的两种写法

直接指定节点（`input` 必须是该节点上真实存在的键）：

```json
"source": { "title": "⚙️ CR Prompt Text", "input": "prompt" }
```

取「该输入当前连线的上游」（同名 loader 区分首尾帧时用这个）：

```json
"source": {
  "linkOf": {
    "node": { "title": "MiniMax H3 参考生成视频" },
    "input": "first_frame",
    "writeInput": "image"
  }
}
```

- `linkOf.node` + `linkOf.input`：从哪个节点的哪个输入出发找上游；
- `linkOf.writeInput`：写到上游节点的哪个输入。省略时默认写 `linkOf.input`
  （上游是 `LoadImage` 时两者通常都是 `image`；上游是别的类时要显式给）。

## Slot

```json
{
  "group": "ref_images",
  "consumer": { "title": "MiniMax H3 参考生成视频" },
  "produce": {
    "kind": "hub",
    "node": { "title": "ZealmanH3素材选择" },
    "carrier": "filename",
    "inputPattern": "ref_image_{i}",
    "inputStartAt": 0
  },
  "businessMin": 1
}
```

| 字段 | 必填 | 规则 |
|---|---|---|
| `group` | 是 | 消费端真实的 autogrow 输入名（`ref_images`，**不是** `ref_image`） |
| `consumer` | 是 | 消费这些平铺键的节点 |
| `produce` | 是 | `direct`（消费端直连加载器）或 `hub`（媒体写进素材选择器）；旧版 `literal`/`link` 仍可读，会自动迁移 |
| `keyPattern` | 否 | 默认 `<group>.<prefix>{i}`；写就必须含 `{i}` |
| `startAt` | 否 | `0`（默认）或 `1`。图里已有键最小下标是 1 时写 `1` |
| `maxCount` | 否 | 产品口径上限；与推断容量取小 |
| `businessMin` | 否 | 业务下限（参考图模式通常 1，音频 0） |

`hub` 必填 `node` / `carrier`（`filename`\|`link`）/ `inputPattern`（含 `{i}`）/ `inputStartAt`（0 或 1）。
`carrier: "link"` 还要给 `loader`（把素材接成连线）。

生产端是加载器（直接接消费端）：

```json
"produce": {
  "kind": "direct",
  "loader": { "class_type": "LoadImage", "input": "image", "inputSource": "graph" }
}
```

- `loader.input` 必须是**真实存在的键名**（`LoadImage → image`、`LoadAudio → audio`）：
  - `inputSource: "graph"` = 从图内同类节点读到；
  - `inputSource: "object_info"` = 从 `/object_info` 读到；
  - `inputSource: "unknown"` = 读不到，此时 `input` 必须写 `null`，编译期报 `LOADER_INPUT_UNKNOWN`。
- `reuse: "linked"` 复用消费端已连着的同类上游（不新建节点）；`"none"`/省略则为每路新建 `cfe_*`。

## Output

```json
{ "keys": ["gifs", "images"], "extensions": ["mp4"], "expectAudio": true }
```

| 字段 | 必填 | 规则 |
|---|---|---|
| `extensions` | **是** | 至少一个，不带点（`mp4` 不是 `.mp4`） |
| `keys` | 否 | `/history` 里 `outputs[<nodeId>]` 的键名。不知道就不写 |
| `expectAudio` | 否 | 默认 `false`；置 `true` 后运行期会校验音轨 |

详见 `output.md`。

## PromptContract

```json
{ "rewrite": "passthrough", "legend": false }
```

| 字段 | 必填 | 规则 |
|---|---|---|
| `rewrite` | 是 | `passthrough`（原样写，**适配时只用这个**）/ `canonical` / `custom` |
| `legend` | 否 | 是否在末尾追加「素材说明」段；适配时一律 `false` |
| `tagImages` | 否 | 图片标签模板，占位符 `{i}`（1 基）。**只在图形真能收参考图时写** |
| `tagAudios` | 否 | 音频标签模板，占位符 `{j}`（1 基） |

详见 `prompt.md`。

## 反例

```json
// 错：用 ordinal 猜首尾帧，重存图就互换
"source": { "class_type": "LoadImage", "ordinal": 2, "input": "image" }
```

```json
// 错：没写 maxSec 字段（不是 null，是整条省略）
"duration": { "minSec": 1, "stepSec": 1, "snap": "up" }
```

```json
// 错：写了 pixels，且与实测表冲突
{ "tier": "720p", "aspect": "16:9", "megapixels": 1.0, "pixels": { "width": 1280, "height": 720 } }
```

```json
// 错：aspect_ratio 写归一值，节点只认完整枚举串
{ "target": { "input": "aspect_ratio" }, "literal": "16:9" }
```
