# 媒体契约：object_info v1/v2 与文件名 widget

## v1

```json
{
  "input": {
    "required": { "image": [["a.png", "b.png"], {}] },
    "optional": { "last_frame": ["IMAGE", {}] }
  },
  "output": ["IMAGE", "MASK"],
  "output_name": ["image", "mask"]
}
```

## v2

```json
{
  "inputs": {
    "file": { "type": "STRING", "image_upload": true, "isOptional": true },
    "last_frame": { "type": "IMAGE", "isOptional": true }
  },
  "outputs": [
    { "index": 0, "name": "image", "type": "IMAGE", "is_list": false }
  ],
  "output_node": false
}
```

## 识别规则

- `type: IMAGE/AUDIO/VIDEO` → 连线媒体槽。
- `type: COMBO/STRING` + `image_upload` / `video_upload` / `audio_upload` / `image_folder` → 文件名媒体槽。
- `type: STRING` + `multiline` / `dynamicPrompts` / `placeholder` → 文本槽。
- v2 的 `isOptional` 与 v1 的 `optional` 等价；`required` 且无 default 才是真必填。
- autogrow：`COMFY_AUTOGROW_V3` 的 `template.input` 决定内层类型；`prefix/names` 决定键名，`min/max` 决定下限/容量。

## 文件名写入

API 格式里 `ref_image_0: "a.png"` 是字符串，不是连线。写入请求图片 = 替换这个字符串。
不要把 `[nodeId, slot]` 塞进文件名键。

## 首尾帧经选择器

模型 `first_frame: [picker, 0]`、`last_frame: [picker, 1]`：

- 先取 picker 的 IMAGE 输出槽顺序；
- 第 0 个 IMAGE 输出 → 第 0 个可写图片键（`ref_image_0`）；
- 第 1 个 IMAGE 输出 → 第 1 个可写图片键（`ref_image_1`）；
- 音频常是 15..17 → 第 0 个音频键 `ref_audio_0`。

不要取「第一个文件名键」，也不要按输入 JSON 键序猜。

## 可选性

- 模型帧输入 optional + 上游模板键 optional → 可以声明 `optional`；
- 请求不提供该帧时，必须清空上游模板键（否则会复用模板图）；
- 清不掉（required / 无 object_info）→ 不要声明该模式，或按 required 处理。
