# 示例：first_last_frame（图内档位不在三档上）

来源：`docs/json/真实参考/MiniMax-H3首尾帧生视频加速.json`（节点 28，不透明 2）。

## 图的关键事实

```
节点 133 MiniMaxH3ImageToVideo · "MiniMax H3 图像转视频"
    prompt 字面量 ""
    width ← 节点 115（ResolutionSelector） · height ← 节点 115（ResolutionSelector）
    length ← 节点 134（ComfyMathExpression）
    first_frame ← 节点 114（LoadImage）
    last_frame ← 节点 142（LoadImage）
```

```
## 时长落点
- 模型节点 133 MiniMaxH3ImageToVideo.length ← 134 ComfyMathExpression「max(5, round(a * 24)) + …」
- 唯一可写点 135 PrimitiveFloat.value = 8（秒）→ transform=identity（写秒）
```

```
## 分辨率落点
- 权威节点 115 ResolutionSelector "分辨率选择器"｜方言 megapixels｜当前 1056×608（measured）
    aspect_ratio 原样值 "16:9 (Widescreen)"（归一见下）
    可写常量 aspect_ratio（aspect）= "16:9 (Widescreen)"，megapixels（megapixels）= 0.6000000000000001，multiple（multiple）= 32
    被模型 width/height 直接消费 → 它就是档位权威
    排除 节点 119 ImageScaleToTotalPixels：预处理缩放：有 megapixels 但没有 aspect_ratio，不决定成片画幅
```

三处要留神：

1. **图内 `megapixels` 是 `0.6000000000000001`**（浮点误差）。这个数字**不要**抄进档位——
   锚点仍是 `0.4 / 0.98 / 2.0`，图内当前值只决定用户打开图时看到的默认清晰度。
2. 短边 608 不落在 480/768/1080。**不要**把它塞进 `480p` 或 `720p`；要用就单独写一条 `608p`。
3. `ImageScaleToTotalPixels` 被排除了：它是预处理缩放，不决定成片画幅。

## 输出（完整 profile，三档 + 一条自定义档）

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
    {
      "tier": "480p",
      "aspect": "16:9",
      "megapixels": 0.4,
      "writes": [
        { "target": { "title": "分辨率选择器", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "分辨率选择器", "input": "megapixels" }, "source": "megapixels" }
      ]
    },
    {
      "tier": "720p",
      "aspect": "16:9",
      "megapixels": 0.98,
      "writes": [
        { "target": { "title": "分辨率选择器", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "分辨率选择器", "input": "megapixels" }, "source": "megapixels" }
      ]
    },
    {
      "tier": "1080p",
      "aspect": "16:9",
      "megapixels": 2,
      "writes": [
        { "target": { "title": "分辨率选择器", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "分辨率选择器", "input": "megapixels" }, "source": "megapixels" }
      ]
    },
    {
      "tier": "608p",
      "aspect": "16:9",
      "megapixels": 0.6,
      "writes": [
        { "target": { "title": "分辨率选择器", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "分辨率选择器", "input": "megapixels" }, "source": "megapixels" }
      ]
    }
  ],
  "prompt": { "rewrite": "passthrough", "legend": false },
  "bindings": [
    {
      "from": "prompt",
      "target": { "title": "MiniMax H3 图像转视频", "input": "prompt" },
      "write": "set",
      "transform": "identity"
    },
    {
      "from": "duration",
      "target": { "title": "MiniMax H3 图像转视频", "input": "length" },
      "write": "setSource",
      "source": { "title": "Float (duration)", "input": "value" },
      "transform": "identity"
    },
    {
      "from": "firstFrame",
      "target": { "title": "MiniMax H3 图像转视频", "input": "first_frame" },
      "write": "setSource",
      "source": {
        "linkOf": { "node": { "title": "MiniMax H3 图像转视频" }, "input": "first_frame", "writeInput": "image" }
      },
      "transform": "identity"
    },
    {
      "from": "lastFrame",
      "target": { "title": "MiniMax H3 图像转视频", "input": "last_frame" },
      "write": "setSource",
      "source": {
        "linkOf": { "node": { "title": "MiniMax H3 图像转视频" }, "input": "last_frame", "writeInput": "image" }
      },
      "transform": "identity"
    }
  ],
  "output": { "extensions": ["mp4"], "expectAudio": true },
  "warnings": ["图内 megapixels 为 0.6（短边 608），已按 608p 单列一档", "产物键名待真机核对"]
}
```

## 为什么提示词用 `set`

生成节点的 `prompt` 在图里是**字面量空字符串**（用户还没填）。字面量就是字面量——
哪怕它是空串，也应该 `write: "set"` 直接改它，而不是去找一个不存在的上游。

## 首尾帧两条绑定的 `source` 长得一样，为什么不算重复

`linkOf.input` 不同（`first_frame` vs `last_frame`），解析时会各自找到自己的上游
（节点 114 / 142）。图里这两个 `LoadImage` 标题完全相同，只有连线能区分——这正是
`linkOf` 存在的理由。若改用 `{class_type: "LoadImage", ordinal: N}`，用户重存一次图就会互换。

## 三档 + 自定义档一共 4 行，会不会太多

不会。档位会乘进编译矩阵，4 行完全在预算内（上限 36）。加 `608p` 的理由是：
产品口径三档是用户预期，而这张图**实测**出来的默认档就是 608p ——
用户在别的工作流里见过 608p，会想在同一个地方也能选它。
