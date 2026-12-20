# 示例：multi_ref（参数汇聚节点 + 容量取小 + 无音频槽）

来源：`docs/json/U06-minimax_h3_多图参考生视频V9.json`（节点 37，不透明 6）。

## 图的关键事实

```
节点 3950 MiniMaxH3ReferenceToVideo · "MiniMax H3 参考生成视频"
    prompt ← 节点 3892（ZealmanH3PickReferenceMedia）
    width ← 节点 3892（ZealmanH3PickReferenceMedia） · height ← 节点 3892（…）
    length ← 节点 3892（ZealmanH3PickReferenceMedia）
    autogrow 组 ref_images、ref_videos、ref_audios
```

四条控制面全在 **3892** 上——这就是「参数汇聚节点」形态。**不要把绑定写到 3950 上**：
3950 的 `prompt` / `width` / `height` / `length` 都是连线，写上去就断链。

```
## 时长落点
- 模型节点 3950 MiniMaxH3ReferenceToVideo.length ← 3892 ZealmanH3PickReferenceMedia
- 唯一可写点 3892 ZealmanH3PickReferenceMedia.seconds = 15（秒）→ transform=identity（写秒）
```

```
## 分辨率落点
- 权威节点 3892 ZealmanH3PickReferenceMedia "ZealmanH3素材选择"｜方言 megapixels｜当前 1504×832（measured）
    可写常量 aspect_ratio（aspect）= "16:9 (Widescreen)"，megapixels（megapixels）= 1.2，multiple（multiple）= 32
```

```
槽位 ref_images：消费端 MiniMaxH3ReferenceToVideo(9) 生产端 ZealmanH3素材选择(6) → 有效 6
    消费端关键值 aspect_ratio="16:9 (Widescreen)"，megapixels=1.2，seconds=15
    生产端节点 3892 键 ref_image_0,ref_image_1,ref_image_2,ref_image_3,ref_image_4,ref_image_5 · 文件参数 无
```

- 消费端声明 9 路，生产端只有 6 个键 → **有效 6**。写 9 会在提交期被 `SLOT_OVERFLOW` 拒。
- `ref_videos` 不是图片槽（标准接口只有图片 / 音频两条），直接忽略。
- `ref_audios` 的消费端有 3 个键，但 3892 上没有任何音频输入键 → 有效容量 0 → **不建音频槽**，
  `refAudios` 写 `{min:0,max:0}`。

```
产物节点 732：VHS_VideoCombine · format="video/h264-mp4" → 扩展名 "mp4"
```

`keys` 不写：没有 `/object_info` 时拿不到 `outputs` 的键名，编一个 `gifs` 反而会让运行期
一直等不到产物。留空时运行期会按扩展名扫。

## 输出（完整 profile）

```json
{
  "requirements": {
    "multi_ref": {
      "mediaShape": "ref_images",
      "firstFrame": "forbidden",
      "lastFrame": "forbidden",
      "refImages": { "min": 1, "max": 6 },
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
        { "target": { "title": "ZealmanH3素材选择", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "ZealmanH3素材选择", "input": "megapixels" }, "source": "megapixels" }
      ]
    },
    {
      "tier": "720p",
      "aspect": "16:9",
      "megapixels": 0.98,
      "writes": [
        { "target": { "title": "ZealmanH3素材选择", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "ZealmanH3素材选择", "input": "megapixels" }, "source": "megapixels" }
      ]
    },
    {
      "tier": "1080p",
      "aspect": "16:9",
      "megapixels": 2,
      "writes": [
        { "target": { "title": "ZealmanH3素材选择", "input": "aspect_ratio" }, "literal": "16:9 (Widescreen)" },
        { "target": { "title": "ZealmanH3素材选择", "input": "megapixels" }, "source": "megapixels" }
      ]
    }
  ],
  "prompt": { "rewrite": "passthrough", "tagImages": "<Picture {i}>", "legend": false },
  "bindings": [
    {
      "from": "prompt",
      "target": { "title": "MiniMax H3 参考生成视频", "input": "prompt" },
      "write": "setSource",
      "source": { "title": "ZealmanH3素材选择", "input": "prompt" },
      "transform": "identity"
    },
    {
      "from": "duration",
      "target": { "title": "MiniMax H3 参考生成视频", "input": "length" },
      "write": "setSource",
      "source": { "title": "ZealmanH3素材选择", "input": "seconds" },
      "transform": "identity"
    }
  ],
  "slots": {
    "images": {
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
  },
  "output": { "extensions": ["mp4"], "expectAudio": true },
  "warnings": ["该图不支持参考音频（3892 上没有音频输入键）", "产物键名待真机核对"]
}
```

## 为什么这么写

| 决定 | 依据 |
|---|---|
| 四条控制面都写到 3892 | 3950 的 `prompt` / `width` / `height` / `length` 全是连线，写它就断链 |
| 时长写 `3892.seconds`、`identity` | 这张图没有公式节点（`formula` 为空），3892 自己收秒并换算帧 |
| `refImages.max = 6` | 消费端 9、生产端 6 → 取小 |
| 不建 `audios` 槽位 | `ref_audios` 有效容量 0；建了只会让编译器报 `LOADER_INPUT_UNKNOWN` |
| `tagImages` 声明了 | `refImages.max = 6 > 0` 且提示词里真有 `<Picture N>` |
| `produce.kind: "literal"` | 生产端 3892 是字面量容器（`ref_image_0..5`），不是加载器 |

## 与 9+3 那份的差别

同样 `multi_ref`，那份的生产端是 9 个独立 `LoadImage` + 3 个 `LoadAudio`，所以走
`produce.kind: "link"` 且音频槽真实可用。**看生产端长什么样，再决定 `produce` 写哪种。**
