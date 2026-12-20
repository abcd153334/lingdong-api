# 示例：text_only（megapixels 方言，产物不透明）

来源：`docs/json/真实参考/Minimax-H3文生视频.json`（节点 20，不透明 3）。

## 图的关键事实

```
节点 87 MiniMaxH3ImageToVideo · "MiniMax H3 图像转视频"
    prompt ← 节点 6（PrimitiveStringMultiline）
    width ← 节点 7（ResolutionSelector） · height ← 节点 7（ResolutionSelector）
    length ← 节点 13（ComfyMathExpression）
```

```
## 时长落点
- 模型节点 87 MiniMaxH3ImageToVideo.length ← 13 ComfyMathExpression「max(5, round(a * 24)) + …」
- 唯一可写点 12 PrimitiveFloat.value = 8（秒）→ transform=identity（写秒）
    帧数公式 fps=24 step=17 base=5
```

```
## 分辨率落点
- 权威节点 7 ResolutionSelector "Resolution Selector (Size)"｜方言 megapixels｜当前 864×480（measured）
    可写常量 aspect_ratio（aspect）= "16:9 (Widescreen)"，megapixels（megapixels）= 0.4
```

```
产物节点 96：不透明（comfyui-videohelpersuite），接收 images+audio → 产物键名未知，按扩展名扫
```

- 产物不透明 → `keys` **留空**（运行期按扩展名扫），扩展名按 `mp4` 兜底并写 `warnings`。
- `expectAudio: true` 因为产物链路里有音频输入（待真机 ffprobe 确认，写进 `warnings`）。

## 输出（完整 profile）

```json
{
  "requirements": {
    "text_only": {
      "mediaShape": "first_frame",
      "firstFrame": "forbidden",
      "lastFrame": "forbidden",
      "refImages": { "min": 0, "max": 0 },
      "refAudios": { "min": 0, "max": 0 }
    }
  },
  "duration": { "minSec": 1, "maxSec": null, "stepSec": 1, "snap": "up" },
  "resolutionTiers": [
    {
      "tier": "480p",
      "aspect": "16:9",
      "megapixels": 0.4,
      "writes": [
        { "target": { "title": "Resolution Selector (Size)", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "Resolution Selector (Size)", "input": "megapixels" }, "source": "megapixels" }
      ]
    },
    {
      "tier": "720p",
      "aspect": "16:9",
      "megapixels": 0.98,
      "writes": [
        { "target": { "title": "Resolution Selector (Size)", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "Resolution Selector (Size)", "input": "megapixels" }, "source": "megapixels" }
      ]
    },
    {
      "tier": "1080p",
      "aspect": "16:9",
      "megapixels": 2,
      "writes": [
        { "target": { "title": "Resolution Selector (Size)", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "Resolution Selector (Size)", "input": "megapixels" }, "source": "megapixels" }
      ]
    }
  ],
  "prompt": { "rewrite": "passthrough", "legend": false },
  "bindings": [
    {
      "from": "prompt",
      "target": { "title": "MiniMax H3 图像转视频", "input": "prompt" },
      "write": "setSource",
      "source": { "title": "Input Text (Prompt)", "input": "value" },
      "transform": "identity"
    },
    {
      "from": "duration",
      "target": { "title": "MiniMax H3 图像转视频", "input": "length" },
      "write": "setSource",
      "source": { "title": "Float (Duration)", "input": "value" },
      "transform": "identity"
    }
  ],
  "output": { "extensions": ["mp4"], "expectAudio": true },
  "warnings": ["产物键名待真机核对（产物节点不透明）", "expectAudio 待真机 ffprobe 确认"]
}
```

## 为什么这么写

| 决定 | 依据 |
|---|---|
| 只声明 `text_only` | 生成节点没有 `first_frame` / `last_frame`，也没有 autogrow 组 |
| 时长写 `Float (Duration).value`、`identity` | 秒数经公式节点换算帧数；停在公式上会把公式改成常数 |
| 分辨率只写 3 行 | 方言 A：`aspect_ratio` 只有 `16:9 (Widescreen)` 一个枚举串，9:16 / 1:1 无可写值 |
| `keys` 留空 | 产物节点不透明，编 `gifs` 会让运行期一直等不到产物 |
| 没有 `tagImages` | `mediaShape: first_frame` 且 `refImages.max = 0`，声明了会越界改写提示词 |
