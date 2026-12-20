# 示例：text_only（门控预设 + 中文键，9 行档位）

来源：`docs/json/U03-minimax_h3_文生视频基础版.json`（节点 21，不透明 3）。

## 图的关键事实

```
节点 137 MiniMaxH3ImageToVideo · "MiniMax H3 图像生成视频"
    prompt 字面量 "Vaporwave title sequence look: …"
    width ← 节点 120（WJILatentPreset） · height ← 节点 120（WJILatentPreset）
    length ← 节点 138（ComfyMathExpression）
```

```
## 时长落点
- 模型节点 137 MiniMaxH3ImageToVideo.length ← 138 ComfyMathExpression「max(5, round(a * 24)) + …」
- 唯一可写点 139 PrimitiveFloat.value = 5（秒）→ transform=identity（写秒）
```

```
## 分辨率落点
- 权威节点 120 WJILatentPreset "📐 Latent预设 (Empty Latent Preset)"｜方言 gatedWidthHeight｜当前 864×480（measured）
    可写常量 预设分辨率（gate）= "自定义"，缩放倍数（multiple）= 32，自定义宽（width）= 864，自定义高（height）= 480
    被模型 width/height 直接消费 → 它就是档位权威
```

看到「gate + width + height 都在同一个节点上」，就是**门控方言**：三条一起写，
先放开闸门再写宽高。少写闸门 = 宽高被忽略。

## 输出（完整 profile，9 行档位）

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
      "write": "set",
      "transform": "identity"
    },
    {
      "from": "duration",
      "target": { "title": "MiniMax H3 图像生成视频", "input": "length" },
      "write": "setSource",
      "source": { "title": "Float (duration)", "input": "value" },
      "transform": "identity"
    }
  ],
  "output": { "extensions": ["mp4"], "expectAudio": true },
  "warnings": ["产物键名待真机核对"]
}
```

## 为什么是 9 行

门控方言没有画幅枚举，画幅完全由写入的宽高决定 → 三档 × 三画幅都能给。
而 megapixels 方言只有图内那一个 `aspect_ratio` 枚举串可写 → 只能 3 行。
这就是 `resolution.md` 里「行数由方言决定」那条规则的具体样子。

## 为什么宽高都写、不只写宽

`WJILatentPreset` 两个都是独立数字输入，只写宽会让高保持图里的旧值（1344/480），
出片画幅变成 864×1344 这种不存在的比例。**成对的输入必须成对写。**
