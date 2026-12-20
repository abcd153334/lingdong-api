# 示例：text_only（提示词是字面量，产物扩展名要兜底）

来源：`docs/json/video_minimax_h3_t2v.json`（节点 22，不透明 2）。

## 图的关键事实

```
节点 140:131 MiniMaxH3ImageToVideo · "MiniMax H3 图像转视频"
    prompt 字面量 "Realistic live-action cinematic look, action movie trailer: …"
    width ← 节点 115（ResolutionSelector） · height ← 节点 115（ResolutionSelector）
    length ← 节点 140:132（ComfyMathExpression）
```

```
## 时长落点
- 模型节点 140:131 MiniMaxH3ImageToVideo.length ← 140:132 ComfyMathExpression「max(5, round(a * 24)) + …」
- 唯一可写点 140:133 PrimitiveFloat.value = 5（秒）→ transform=identity（写秒）
```

```
## 分辨率落点
- 权威节点 115 ResolutionSelector "分辨率选择器"｜方言 megapixels｜当前 864×480（measured）
    可写常量 aspect_ratio（aspect）= "16:9 (Widescreen)"，megapixels（megapixels）= 0.4
```

```
产物节点 145：SaveVideo · 图内没有可用的 format 事实，扩展名需按类别默认或真机确认
```

注意：节点 id 带冒号（`140:131`）是子图前缀，**不能**写进 `NodeRef`。标题唯一，用 `title`。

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
    }
  ],
  "output": { "extensions": ["mp4"], "expectAudio": true },
  "warnings": ["扩展名按 SaveVideo 的默认值给 mp4（图内无 format 事实）", "产物键名待真机核对"]
}
```

## 为什么这么写

| 决定 | 依据 |
|---|---|
| `prompt` 用 `write: "set"` | 生成节点的 `prompt` 在图里就是字符串字面量，没有上游可改 |
| 扩展名 `mp4` | `SaveVideo` 的类别默认；图里 `format` 不是 mime（或不存在），不能拿它当扩展名 |
| 不用节点 id 当 NodeRef | `140:131` 是子图前缀，用户重存图会变；标题唯一就用标题 |
| `maxSec: null` | 图上没有上限事实；`max(5, …)` 的 5 是帧 |

## 与上一份的差别

同样是 `text_only` + megapixels 方言，差别只有两处：提示词写回方式（`set` vs `setSource`）、
产物扩展名来源（类别默认 vs `format` 事实）。**这正是「按事实写、不按模板套」的意思。**
