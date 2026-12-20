# 示例：multi_ref 9+3（加载器槽位 + 参考音频）

来源：`docs/json/真实参考/Minimax-H3 9+3全能参考.json`（节点 32，不透明 3）。

## 图的关键事实

```
节点 153 MiniMaxH3ReferenceToVideo · "MiniMax H3 参考转视频"
    prompt ← 节点 151（PrimitiveStringMultiline）
    width ← 节点 133（ResolutionSelector） · height ← 节点 133（ResolutionSelector）
    length ← 节点 150（ComfyMathExpression）
    autogrow 组 ref_images、ref_audios
```

```
## 时长落点
- 模型节点 153 MiniMaxH3ReferenceToVideo.length ← 150 ComfyMathExpression「max(5, round(a * 24)) + …」
- 唯一可写点 143 PrimitiveFloat.value = 10（秒）→ transform=identity（写秒）
    帧数公式 fps=24 step=17 base=5
```

```
槽位 ref_images：消费端 MiniMaxH3ReferenceToVideo(9) 生产端 LoadImage(1)+…+(9) → 有效 9
    生产端节点 154 键 image · 文件参数 image
槽位 ref_audios：消费端 MiniMaxH3ReferenceToVideo(3) 生产端 LoadAudio(1)+…+(3) → 有效 3
    生产端节点 166 键 audio · 文件参数 audio
```

```
## 加载器候选（槽位 produce.kind=link 时用）
- 节点 154 LoadImage · 文件参数 "image"
- 节点 166 LoadAudio · 文件参数 "audio"
```

生产端是**多个独立 loader**（每个算 1，累加），不是字面量容器 → `produce.kind: "link"`。
`LoadAudio` 的文件键是 `audio`，**不是** `image`。

## 输出（完整 profile）

```json
{
  "requirements": {
    "multi_ref": {
      "mediaShape": "ref_images",
      "firstFrame": "forbidden",
      "lastFrame": "forbidden",
      "refImages": { "min": 1, "max": 9 },
      "refAudios": { "min": 0, "max": 3 }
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
      "target": { "title": "MiniMax H3 参考转视频", "input": "prompt" },
      "write": "setSource",
      "source": { "title": "Input Text (Prompt)", "input": "value" },
      "transform": "identity"
    },
    {
      "from": "duration",
      "target": { "title": "MiniMax H3 参考转视频", "input": "length" },
      "write": "setSource",
      "source": { "title": "Float (Duration)", "input": "value" },
      "transform": "identity"
    }
  ],
  "slots": {
    "images": {
      "group": "ref_images",
      "consumer": { "title": "MiniMax H3 参考转视频" },
      "produce": {
        "kind": "direct",
        "loader": { "class_type": "LoadImage", "input": "image", "inputSource": "graph" }
      },
      "businessMin": 1
    },
    "audios": {
      "group": "ref_audios",
      "consumer": { "title": "MiniMax H3 参考转视频" },
      "produce": {
        "kind": "direct",
        "loader": { "class_type": "LoadAudio", "input": "audio", "inputSource": "graph" }
      },
      "businessMin": 0
    }
  },
  "output": { "extensions": ["mp4"], "expectAudio": true },
  "warnings": ["产物键名待真机核对（产物节点不透明）", "expectAudio 待真机 ffprobe 确认"]
}
```

## 为什么这么写

| 决定 | 依据 |
|---|---|
| `produce.kind: "link"` | 生产端是 9 个独立 `LoadImage`，不是字面量容器 |
| `loader.input: "image"` / `"audio"` | 事实清单的「加载器候选」逐字给出的文件参数名 |
| `reuse: "linked"` | 复用消费端已连着的同类上游，避免每次运行都在图里新建 9 个 `cfe_*` 节点 |
| `refAudios.max = 3` | 消费端 3、生产端 3 个 `LoadAudio` → 取小仍为 3 |
| 没有 `tagImages` | `refImages.max = 9 > 0`，但这份图的提示词里没有 `<Picture N>` 编号标签 → 不声明 |
| `min: 1`（图片）/ `0`（音频） | 参考图模式不带图跑没有意义；音频是可选增强 |

## 与 U06 那份的差别

| | 本份（9+3） | U06 |
|---|---|---|
| 生产端 | 9 个 `LoadImage` + 3 个 `LoadAudio` | 一个 `ZealmanH3素材选择` 字面量容器 |
| `produce` | `link` | `literal` |
| 音频槽 | 真实可用（max 3） | 容量 0，不建槽位 |
| 控制面落点 | 生成节点 153 的上游（选择器 / 文本节点 / 公式原语） | 全部汇聚在 3892 一个节点上 |
