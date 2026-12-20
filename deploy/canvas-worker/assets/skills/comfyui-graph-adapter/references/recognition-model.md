# 通用识别模型（先看这一篇）

本适配器不再按节点类名或键名猜槽位。所有识别都走同一套顺序：

1. `/object_info` 声明类型（IMAGE / AUDIO / VIDEO / STRING / INT / FLOAT / COMBO / LATENT / CONDITIONING …）
2. 文件上传标记（`image_upload` / `video_upload` / `audio_upload` / `image_folder`）
3. autogrow 模板内层类型（`COMFY_AUTOGROW_V3` 的 `template.input`）
4. 文本元数据（`multiline` / `dynamicPrompts` / `placeholder`）
5. 值证据（媒体扩展名 / 长文本）
6. tooltip / description / 标题词法（first frame / last frame / prompt / duration …）
7. 图内连线类型（上游输出是 IMAGE/AUDIO/VIDEO/STRING …）
8. registry 缓存（最后一级，仅补充已知类）

## 角色

- `text`：文本槽
- `media_image` / `media_audio` / `media_video`：通用媒体槽
- `frame_first` / `frame_last` / `frame_init` / `frame_source`：具名帧
- `ref_image` / `ref_audio` / `ref_video`：autogrow 参考组
- `duration` / `width` / `height` / `aspect` / `megapixels` / `seed`：控制槽
- `model` / `clip` / `vae` / `latent` / `conditioning`：类型角色
- `unknown`：证据不足，禁止据此猜写入点

## 帧角色

帧角色必须有语义信号：名称词表、tooltip/description、或同节点上的 first/last 成对语义。
**两个没有任何语义标记的 IMAGE 输入不是首/尾帧**，只记 `media_image`，并产出 `FRAME_ROLE_UNRESOLVED`。
只有图外业务语义（哪张图是首帧）才允许问用户。

## hub / loader

- loader：有媒体输出 + 可写媒体文件名 widget → 写它的文件参数。
- hub：媒体输出被下游媒体输入消费，且自身有媒体入口 → 写 hub 自己的可写键。
- 参数化 hub：媒体输出没有被任何下游消费 → 它不是素材 hub，不要求素材。
- 生产端不存在：消费端有媒体输入但无上游 → 可新建 loader。

类名不是判据：`*Pick*` / `*Select*` / `*Reference*` 只说明作者意图，不能替代图内证据。

## 可写性

- 落点必须真实存在：`ref_image_0` 这类键必须来自图内已有键或 `/object_info`。
- 输出槽 → 可写键按「同类媒体第 n 个输出槽 ↔ 同类第 n 个可写键」映射。
- 写不进去就报 `MEDIA_WRITE_INPUT_UNKNOWN`，不要取「第一个文件名键」。
