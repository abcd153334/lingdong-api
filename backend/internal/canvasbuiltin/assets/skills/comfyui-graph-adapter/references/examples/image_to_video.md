# 示例：image_to_video（一个首帧 loader）

来源：`docs/json/真实参考/Minimax-H3 图生视频加速.json`（节点 26，不透明 2）。

## 图的关键事实

```
节点 113 MiniMaxH3ImageToVideo · "MiniMax H3 图像转视频"
    prompt ← 节点 118（PrimitiveStringMultiline）
    width ← 节点 107（ResolutionSelector） · height ← 节点 107（ResolutionSelector）
    length ← 节点 117（ComfyMathExpression）
    first_frame ← 节点 123（LoadImage）
```

```
## 时长落点
- 模型节点 113 MiniMaxH3ImageToVideo.length ← 117 ComfyMathExpression「max(5, round(a * 24)) + …」
- 唯一可写点 101 PrimitiveFloat.value = 10（秒）→ transform=identity（写秒）
```

```
## 分辨率落点
- 权威节点 107 ResolutionSelector "Resolution Selector (Size)"｜方言 megapixels｜当前 864×480（measured）
    可写常量 aspect_ratio（aspect）= "16:9 (Widescreen)"，megapixels（megapixels）= 0.4
```

## 输出（完整 profile）

```json
{
  "requirements": {
    "image_to_video": {
      "mediaShape": "first_frame",
      "firstFrame": "required",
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
    },
    {
      "from": "firstFrame",
      "target": { "title": "MiniMax H3 图像转视频", "input": "first_frame" },
      "write": "setSource",
      "source": {
        "linkOf": {
          "node": { "title": "MiniMax H3 图像转视频" },
          "input": "first_frame",
          "writeInput": "image"
        }
      },
      "transform": "identity"
    }
  ],
  "output": { "extensions": ["mp4"], "expectAudio": true },
  "warnings": ["产物键名待真机核对（产物节点不透明）"]
}
```

## 为什么首帧绑定必须写

这是最容易漏的一条：**少了 `firstFrame` 绑定，编译矩阵照样全绿**（矩阵只校验「不报错」），
但运行期用户选的首帧不会被写进任何节点——界面显示「已带首帧」，出片却是纯文生。
所以 `bindings` 里必须出现 `from: "firstFrame"`。

写法上：

- `target` 写生成节点的 `first_frame`（语义归属）；
- `source` 用 `linkOf` 指向同一个输入，让它去上游找那个 `LoadImage`；
- `writeInput: "image"` 是上游 `LoadImage` 上真实的键名。

**不要**写成 `{"class_type": "LoadImage", "ordinal": 1}`：图里有多个 `LoadImage` 时，
序号会随用户重存图变化，首帧与尾帧会互换。

## 为什么尾帧一条都不写

`lastFrame: "forbidden"`：这个图的生成节点没有 `last_frame` 输入。写一条尾帧绑定，
提交期会被 `REQUIREMENT_MISMATCH` / `NODE_MISSING` 拒。

## 没有 `tagImages`

`refImages.max = 0`。哪怕提示词文本里出现 `<Picture 1>`（指的就是这张首帧），也不能声明
`tagImages`——运行期会按参考图序号重写提示词，把首帧引用改成越界序号。
