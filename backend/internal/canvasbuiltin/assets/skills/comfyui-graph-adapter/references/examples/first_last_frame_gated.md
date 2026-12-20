# 示例：first_last_frame（门控预设 9 行 + 提示词节点 + 标签陷阱）

来源：`docs/json/U02-minimax_h3_lightX2v首尾帧图生视频加速版V2.json`（节点 26，不透明 3）。

## 图的关键事实

```
节点 105:104 MiniMaxH3ImageToVideo · "MiniMax H3 图像生成视频"
    prompt ← 节点 136（CR Prompt Text）
    width ← 节点 122（WJILatentPreset） · height ← 节点 122（WJILatentPreset）
    length ← 节点 105:107（ComfyMathExpression）
    first_frame ← 节点 114（LoadImage）
    last_frame ← 节点 128（LoadImage）
```

```
## 时长落点
- 模型节点 105:104 MiniMaxH3ImageToVideo.length ← 105:107 ComfyMathExpression「max(5, round(a * 24)) + …」
- 唯一可写点 105:111 PrimitiveFloat.value = 5（秒）→ transform=identity（写秒）
```

```
## 分辨率落点
- 权威节点 122 WJILatentPreset "📐 Latent预设 (Empty Latent Preset)"｜方言 gatedWidthHeight｜当前 768×1344（measured）
    可写常量 预设分辨率（gate）= "自定义"，缩放倍数（multiple）= 32，自定义宽（width）= 768，自定义高（height）= 1344
```

```
## 提示词候选
- 节点 136 CR Prompt Text.prompt · "⚙️ CR Prompt Text" · 值 "…<Picture 1> … <Picture 2>…"
    写入到 105:104.MiniMaxH3ImageToVideo.prompt
```

## 输出（完整 profile，9 行档位）

```json
{
  "requirements": {
    "first_last_frame": {
      "mediaShape": "first_frame",
      "firstFrame": "required",
      "lastFrame": "required",
      "refImages": { "min": 0, "max": 0 },
      "refAudios": { "min": 0, "max": 0 }
    }
  },
  "duration": { "minSec": 1, "maxSec": null, "stepSec": 1, "snap": "up" },
  "resolutionTiers": [
    { "tier": "480p", "aspect": "16:9", "megapixels": 0.4, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] },
    { "tier": "720p", "aspect": "16:9", "megapixels": 0.98, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] },
    { "tier": "1080p", "aspect": "16:9", "megapixels": 2, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] },
    { "tier": "480p", "aspect": "9:16", "megapixels": 0.4, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] },
    { "tier": "720p", "aspect": "9:16", "megapixels": 0.98, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] },
    { "tier": "1080p", "aspect": "9:16", "megapixels": 2, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] },
    { "tier": "480p", "aspect": "1:1", "megapixels": 0.4, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] },
    { "tier": "720p", "aspect": "1:1", "megapixels": 0.98, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] },
    { "tier": "1080p", "aspect": "1:1", "megapixels": 2, "writes": [
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "预设分辨率" }, "literal": "自定义" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义宽" }, "source": "width" },
      { "target": { "title": "📐 Latent预设 (Empty Latent Preset)", "input": "自定义高" }, "source": "height" } ] }
  ],
  "prompt": { "rewrite": "passthrough", "legend": false },
  "bindings": [
    {
      "from": "prompt",
      "target": { "title": "MiniMax H3 图像生成视频", "input": "prompt" },
      "write": "setSource",
      "source": { "title": "⚙️ CR Prompt Text", "input": "prompt" },
      "transform": "identity"
    },
    {
      "from": "duration",
      "target": { "title": "MiniMax H3 图像生成视频", "input": "length" },
      "write": "setSource",
      "source": { "title": "Float (duration)", "input": "value" },
      "transform": "identity"
    },
    {
      "from": "firstFrame",
      "target": { "title": "MiniMax H3 图像生成视频", "input": "first_frame" },
      "write": "setSource",
      "source": {
        "linkOf": { "node": { "title": "MiniMax H3 图像生成视频" }, "input": "first_frame", "writeInput": "image" }
      },
      "transform": "identity"
    },
    {
      "from": "lastFrame",
      "target": { "title": "MiniMax H3 图像生成视频", "input": "last_frame" },
      "write": "setSource",
      "source": {
        "linkOf": { "node": { "title": "MiniMax H3 图像生成视频" }, "input": "last_frame", "writeInput": "image" }
      },
      "transform": "identity"
    }
  ],
  "output": { "extensions": ["mp4"], "expectAudio": true },
  "warnings": ["提示词里的 <Picture 1>/<Picture 2> 指首帧/尾帧，不要转成参考图标签", "产物键名待真机核对"]
}
```

## 三个坑，这一份全踩齐了

### 1. 提示词来源键不是 `value`

`⚙️ CR Prompt Text` 上存文本的键名叫 **`prompt`**（不是 `value`）。
`source.input` 必须逐字用事实清单给的那个键名。

### 2. `<Picture 1>` 在这里指首尾帧

提示词里确实有 `<Picture 1>` / `<Picture 2>`，但这是**首尾帧图**（`refImages.max = 0`）。
所以 `prompt` 里**不能**出现 `tagImages`。判据是「这个模式真的能收参考图吗」，
不是「文本里有没有标签」。声明了会导致运行期把首尾帧引用改写成越界序号。

### 3. 门控没放开，宽高白写

`预设分辨率` 当前值恰好是 `自定义`，看起来「已经是自定义了，不用写」——但用户可能把它改成
`1024x1024 (1:1)`，那样宽高立刻失效。所以三条必须一起写，**每次都显式放开闸门**。
