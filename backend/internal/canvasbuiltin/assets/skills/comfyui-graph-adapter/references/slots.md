# 槽位（autogrow）与加载器

ComfyUI 的「参考图 / 参考音频」在 API 层是一组**平铺的输入键**，不是数组。
新版节点用 `COMFY_AUTOGROW_V3` 声明，两种序列化形态都出现过。

## 形态 A：`{prefix, min, max}`

```json
["COMFY_AUTOGROW_V3", {
  "template": { "input": { "required": { "ref_image": ["IMAGE", {}] } } },
  "prefix": "ref_image_", "min": 0, "max": 9
}]
```

- 消费端键名：`<group>.<prefix><i>`，例如 `ref_images.ref_image_0`
- 容量 = `max`

## 形态 B：`{names, min}`

```json
["COMFY_AUTOGROW_V3", {
  "template": { "input": { "required": { "ref_image": ["IMAGE", {}] } } },
  "names": ["ref_image_a", "ref_image_b"], "min": 1
}]
```

- 消费端键名：`<group>.<name>`，例如 `ref_images.ref_image_a`
- 容量 = `names.length`

## 有效容量（唯一规则）

```
消费端容量 = names.length 或 max（没有 object_info 时按图内已出现的键数推断）
生产端容量 = 该节点上与消费端同组的键数（ref_image_0..5 → 6）
           或 多个独立 loader 时每个算 1，累加
有效容量   = min(消费端容量, 生产端容量, maxCount)
有效下限   = max(消费端.min, businessMin, 生产端必填键数)
```

事实清单的槽位行直接给了几个数：

```
槽位 ref_images：消费端 MiniMaxH3ReferenceToVideo(9) 生产端 ZealmanH3素材选择(6) → 有效 6
```

把**有效**那个数写进 `requirements.<mode>.refImages.max`（音频同理 `refAudios.max`）。

### 生产端不可知时

生产端如果是不透明节点（丢了 `class_type`），数不到键：

- `max` 写**图内已出现的数量**；
- `warnings` 写「生产端容量未确认，取图内已出现数量 N」。

**不要**因为消费端声明了 9 就写 9：超出生产端的那些路没有对应输入，提交期会 `SLOT_OVERFLOW`。

### 上下界打架时

`有效容量 < 有效下限`（例如消费端 `max=2` 但 `min=3`）→ 该槽位在任何模式下都填不满。
这时不要「凑一个中间值」：把下限降到可满足的值并在 `warnings` 说明，
或者 `ask_user` 确认这张图是不是本来就不该声明这个模式。

## `produce` 的三种写法（按「媒体落到哪里」分）

先判断这张图的媒体是被**谁**消费的：

- 消费端 `ref_images.*` / `ref_audios.*` 直接连着 `LoadImage` / `LoadAudio` → `direct`；
- 消费端那些键连的是一个**素材选择器**（hub，例如 `ZealmanH3PickReferenceMedia`），
  媒体要从 hub 自己的输入进去 → `hub`。hub 又分两种载体：
  - 节点上是**文件名字符串键**（`ref_image_0..8`）→ `carrier: "filename"`；
  - 节点上是 **IMAGE/AUDIO 连线输入**（`image_1..9` / `audio_1..3`）→ `carrier: "link"`。

> **铁律：hub 存在时，消费端 `ref_*` 连线一律不动。**
> 那组连线是图作者按 hub 的**输出槽号**接好的（`ref_audio_i → 15+i`、`ref_image_i → i`）。
> 重连成 `[hubId, 素材序号]` 等于把音频输入接到 0 号图像输出，ComfyUI 会报
> `Return type mismatch between linked nodes`；同时 hub 自己失去素材，运行期抛
> `No reference media connected`。

### 参数化 hub：只喂 prompt/宽高/时长

选择器/参数汇聚节点如果**媒体输出没有被任何下游消费**，它只是一个参数节点：
不需要素材，也不应该报 `HUB_STARVED`。判据是图内连线，不是类名或“它看起来像素材选择器”。

### 首尾帧经 hub：写 hub 的可写键

模型 `first_frame: [hub, 0]`、`last_frame: [hub, 1]` 时：

- hub 第 0 个 IMAGE 输出 → 第 0 个可写图片键（`ref_image_0`）；
- hub 第 1 个 IMAGE 输出 → 第 1 个可写图片键（`ref_image_1`）；
- binding 直接写 hub 的键（`write:"set"`，值是文件名），不要写模型帧输入。

不要取“第一个文件名键”：首帧和尾帧会被写到同一个键。

### 形态一：`direct`（消费端直连加载器）

```json
"produce": {
  "kind": "direct",
  "loader": { "class_type": "LoadImage", "input": "image", "inputSource": "graph" }
}
```

运行期：每个素材一台 loader，`consumer.inputs[ref_images.ref_image_<i>] = [cfe_images_<i>, 0]`。

#### 真实案例：U06 V9（9 图 + 3 音）

`ZealmanH3PickReferenceMedia` 上同时有 `ref_image_0..8` 与 `ref_audio_0..2` 两组**文件名字符串**，
消费端 `MiniMaxH3ReferenceToVideo` 的 `ref_images.*` / `ref_audios.*` 分别连到 hub 的 0..8 / 15..17。
正确写法就是两个 `carrier:"filename"` 的 hub 槽：

```json
"slots": {
  "images": {
    "group": "ref_images",
    "consumer": { "title": "MiniMax H3 参考生成视频" },
    "keyPattern": "ref_images.ref_image_{i}",
    "startAt": 0,
    "maxCount": 9,
    "produce": {
      "kind": "hub",
      "node": { "title": "ZealmanH3素材选择" },
      "carrier": "filename",
      "inputPattern": "ref_image_{i}",
      "inputStartAt": 0,
      "inputKeys": ["ref_image_0", "ref_image_1", "ref_image_2", "ref_image_3", "ref_image_4", "ref_image_5", "ref_image_6", "ref_image_7", "ref_image_8"]
    }
  },
  "audios": {
    "group": "ref_audios",
    "consumer": { "title": "MiniMax H3 参考生成视频" },
    "keyPattern": "ref_audios.ref_audio_{i}",
    "startAt": 0,
    "maxCount": 3,
    "produce": {
      "kind": "hub",
      "node": { "title": "ZealmanH3素材选择" },
      "carrier": "filename",
      "inputPattern": "ref_audio_{i}",
      "inputStartAt": 0,
      "inputKeys": ["ref_audio_0", "ref_audio_1", "ref_audio_2"]
    }
  }
}
```

注意：即使 `/object_info` 声明的是 `image_1..9` / `audio_1..3` 连线输入，只要**图里实际是**
`ref_image_*` / `ref_audio_*` 文件名字符串，就以图内键为准，carrier 必须是 `filename`。
宿主现在会按图内证据选载体；你写 profile 时也照 facts 的 `carrier` 抄。

## 形态二：`hub` + `carrier: "filename"`

```json
"produce": {
  "kind": "hub",
  "node": { "title": "ZealmanH3素材选择" },
  "carrier": "filename",
  "inputPattern": "ref_image_{i}",
  "inputStartAt": 0
}
```

运行期：`hub.inputs[ref_image_<i>] = 文件名`；**消费端连线不动**。

- `inputPattern` 的 `{i}` 是 hub 的**输入槽序号**（从 `inputStartAt` 起）；
- 容量取 `min(产品上限, hub 上真实存在的键数)`：图里只序列化了 6 个 `ref_image_*`，
  就只能接 6 张（多写的键节点不认识）；
- N 变小时删 hub 上多出来的旧键，并删消费端多余槽键（它们会指向已空的输出）。

### 形态三：`hub` + `carrier: "link"`

```json
"produce": {
  "kind": "hub",
  "node": { "title": "ZealmanH3素材选择" },
  "carrier": "link",
  "inputPattern": "image_{i}",
  "inputStartAt": 1,
  "loader": { "class_type": "LoadImage", "input": "image", "inputSource": "object_info" }
}
```

运行期：为每个素材新建 `cfe_images_<i>` 并连到 `hub.inputs[image_<i+1>]`；消费端仍不动。

- 这一形态的输入名**只能来自 `/object_info`**：图里没连线的输入不会被序列化，
  按 `image_1` 猜写等于把素材塞进不存在的键（节点照样报「没有素材」）。
- 读不到元数据就不要声明槽位：报 `HUB_MEDIA_INPUT_UNKNOWN`，让用户连上 ComfyUI 重新识别。

### 旧写法（已废弃，读时自动迁移）

`kind: "literal"` 等价于 `hub + carrier:"filename"`；`kind: "link"` 等价于 `direct`。
新写的 profile 不要再用这两个名字。

### 加载器字段（`direct` 与 `hub/link` 共用）

```json
"loader": { "class_type": "LoadImage", "input": "image", "inputSource": "graph" }
```

- `loader.input` 必须是**图内同类节点上真实存在的键名**。事实清单的「加载器候选」段直接给了：

  ```
  - 节点 154 LoadImage · 文件参数 "image"
  - 节点 166 LoadAudio · 文件参数 "audio"
  ```

  注意 `LoadAudio` 的文件键是 `audio`，**不是** `image`。

- `inputSource` 四选一：
  - `"graph"`：从图内同类节点读到（最常用）
  - `"object_info"`：从 `/object_info` 读到
  - `"convention"`：**图内读不到**，按核心约定给 `LoadImage.image` / `LoadAudio.audio`。
    用在「生产端不可写」的图上：媒体全挂在一个没有上传键的选择器（`*PickReferenceMedia` 之类）上，
    提交期会为每个素材新建 `cfe_images_<i>` / `cfe_audios_<i>` 并重连消费端键。
    这条路径会绕过选择器上的裁剪/缩放参数，必须在 `warnings` 里写明（`INJECT_BYPASSES_PREPROCESS`）。
  - `"unknown"`：读不到且没有任何约定可用 → `input` 必须写 `null`，编译期报 `LOADER_INPUT_UNKNOWN`

  **不要**在读不到时填 `image` 这类默认值。宁可报错让用户补，也不要提交期才发现。

- `reuse: "linked"`：复用消费端已经连着的同类上游，不新建节点。
  设为 `"none"` 或省略时，运行期会为每个素材新建 `cfe_images_<i>` 节点并连线。

- 新建 loader 是**唯一允许的图结构变化**。视频参考（`ref_videos.*`）不建槽：本产品没有视频输入，
  提交期按「必填带默认→保留 / 可选→断链 / 必填无默认→拒绝」三态处理。

## `startAt`：0 基还是 1 基

图里两种写法都真实存在：

| 图内已有的键 | 基 | `startAt` |
|---|---|---|
| `ref_image_0`、`ref_image_1` | 0 基 | 不写（默认 0）或写 `0` |
| `image1`、`image2` | 1 基 | 写 `1` |

不写时按图内已有键推断（有 `…0` 就是 0 基，最小是 1 就是 1 基）。**推断不出来时按 0**。

写错的后果不是报错而是**静默失效**：1 基的图里写 `image0`，那个键不在 autogrow 组里，
提交时被服务端当未知输入丢掉，表现为「参考图没生效」但导出不报错。所以：

- 图里已有键最小下标是 1 → 明确写 `startAt: 1`；
- 图里一个键都没有（空槽位）且无法确认 → 保持默认 0，并在 `warnings` 标注「键基未确认」。

## `maxCount`：产品口径收窄

图里能接 9 张、但产品只支持 N 张时：

```json
"maxCount": 3
```

它会与推断容量取小，最终 `refImages.max = min(9, N)`。作用是把「产品不支持的数量」
在声明阶段就裁掉，而不是等运行期截断——截断是静默丢素材，用户看到的是「我选了 5 张只用了 3 张」。

不写 `maxCount` 就完全按图的能力（`max = 9`）。

## 只声明真实存在的槽

- 消费端有 `ref_audios`，但生产端没有任何 audio loader → 音频槽**不可用**，
  `refAudios` 写 `{min:0,max:0}`，并在 `warnings` 说明「该图不收参考音频」。
- 反过来：生产端有 audio loader、消费端有 `ref_audios` 键 → 音频**可用**，容量必须写进
  `requirements.<该图实际使用的模式>.refAudios.max`。这张图是 `image_to_video` 也照写——
  单图 + 参考音色是合法组合，不要因为模式名不是 `multi_ref` 就把音频丢掉。
- 同一个节点可能同时有 `ref_images` / `ref_videos` / `ref_video_audios`。
  标准接口只有图片与音频两条槽，**不要**把 `ref_videos` 当图片槽，也不要为它声明槽位。
- 只有音频没有图（如音频驱动口型）不在本产品支持范围：`refImages` 写 `{0,0}` 并说明。

## 反例

```json
// 错：group 少了复数 s —— 消费端根本没有 ref_image.* 键
"slots": { "images": { "group": "ref_image", "produce": { "kind": "hub", "carrier": "filename", "inputPattern": "ref_image_{i}", "inputStartAt": 0 } } }
```

```json
// 错：给 LoadAudio 填 image
"produce": { "kind": "direct", "loader": { "class_type": "LoadAudio", "input": "image" } }
```

```json
// 错：1 基的 hub 输入没写 inputStartAt —— 写出去的 image0 被服务端静默丢弃
"slots": { "images": { "group": "images", "keyPattern": "images.image{i}",
  "produce": { "kind": "hub", "node": { "title": "…" }, "carrier": "filename", "inputPattern": "image{i}", "inputStartAt": 1 } } }
```
