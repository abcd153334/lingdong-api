# 常见节点族：它们是什么、要不要写进 profile

读这份文档的时机：事实清单里出现你认不出的 `class_type`，或你要判断「这个节点改了会不会影响产物」。

**总原则：类名可能带前缀/后缀（`WanVideoSampler` / `WanVideoSamplerAdvanced`），也可能被作者改名。一切以 facts 里的实际 `class_type` 与 `object_info` 为准，不要把本文的字符串当枚举值写进 profile。**

## 一、生成 / 采样（产物由它决定）

| 类名（常见写法） | 作用 | 什么时候要看它 |
|---|---|---|
| `KSampler` / `KSamplerAdvanced` | 潜空间去噪采样，视频/图像生成的核心 | 决定 `steps` / `cfg` / `sampler_name` / `scheduler` / `denoise`；它常是「生成节点」本身 |
| `SamplerCustom` / `SamplerCustomAdvanced` | 新版可组合采样入口（配合 guider/sigmas） | 图里有它时，`steps` 可能不在它上面，而在 `BasicScheduler` 一类节点 |
| `WanVideoSampler` | Wan 系列视频采样（第三方节点包） | 视频生成主节点；分辨率/帧数常由同族 loader 或 scheduler 决定 |
| `HunyuanVideoSampler` | HunyuanVideo 采样 | 同上 |
| `LTXVScheduler` / `LTXVConditioning` | LTX-Video 的调度与条件 | 帧数/步数常在这里，不在 sampler 上 |
| `ADE_AnimateDiffLoaderGen1` | AnimateDiff 运动模块注入 | 影响运动幅度与一致性，不影响分辨率 |
| `SVD_img2vid_Conditioning` | SVD 图生视频条件 | 它的 `video_frames` / `motion_bucket_id` 决定帧数与运动强度 |

**判据**：一个节点如果输出 `LATENT` 且下游接 `VAEDecode` / 视频解码，它多半就是「生成节点」；产品的 `durationSec` / 分辨率应当写到它的上游控制点，而不是它自己的 `width/height`（见 `control-surfaces.md`）。

## 二、加载器（决定「用哪个模型」，通常不写）

| 类名 | 作用 | 备注 |
|---|---|---|
| `CheckpointLoaderSimple` | 一体化加载 ckpt（UNET+CLIP+VAE） | `ckpt_name` 是 combo，值随本机 models 目录变化 |
| `UNETLoader` / `DualCLIPLoader` / `VAELoader` | 分离加载（Flux / SD3 / 视频模型常见） | 同上，`unet_name` / `clip_name` 是 combo |
| `LoraLoader` / `LoraLoaderModelOnly` | 加载 LoRA，`strength_model` / `strength_clip` 一般 0–1 | **不进 profile**：用户的风格资产，改了会变风格 |

**判据**：加载器里的名字类输入都是 combo，写入值必须来自 facts 或 `object_info` 的实际候选，不能凭印象拼字符串。

## 三、条件与提示词

| 类名 | 作用 |
|---|---|
| `CLIPTextEncode` | 正/负提示词编码；`text` 是提示词入口 |
| `ConditioningCombine` / `ConditioningConcat` | 合并多路条件（多图参考常见） |
| `FluxGuidance` | Flux 的 guidance 强度 |

**写 profile 时**：只把「提示词写哪个节点的哪个输入」告诉编译器（`profile.prompt`），不要把提示词正文写进 profile——正文由产品层每次提交时给。

## 四、参考素材槽位

| 类名 | 作用 |
|---|---|
| `LoadImage` | 参考图/首帧；`image` 是文件名 |
| `LoadAudio` | 参考音频；`filename` 是文件名 |
| 各类 `*_autogrow` 消费节点 | autogrow 组的宿主；组的键名（如 `ref_images.ref_image_0`）由 `slots` 描述 |

参考图与音频的**数量**由 `requirements[mode].refImages/refAudios` 声明，不由加载器数量决定。

## 五、后处理（影响产物画质，不影响可提交性）

| 类名 | 作用 | 是否影响 profile 的档位/时长 |
|---|---|---|
| `VAEDecode` / `VAEEncode` | 潜空间 ↔ 像素 | 否 |
| `ImageUpscaleWithModel` / `UltimateSDUpscale` | 放大 | 否；但会改变最终像素，档位的 `pixels` 应描述**生成时**的尺寸 |
| `ImageScale` / `ImageResize` | 缩放 | 否 |
| `RIFE VFI` / `FILM VFI` | 插帧 | 否；但会改变**成片帧率**，不要据此推 `durationSec` |

**关键区分**：`control-surfaces.md` 说的「只影响中间张量」的节点，就是这一族。它们改了不会让矩阵失败，也不该出现在 `resolutionTiers[].writes` 里。

## 六、遇到不认识的节点怎么办

1. 先用 `graph.query` 按 `class_type` 查它，看输入/输出与是否 opaque。
2. 再看 `object_info` 里它的输入规格（有 `object_info` 时容量与 combo 候选以它为准）。
3. 仍然判断不了「它是否影响产物」时：**不要写进 profile**，并在 `warnings` 里留一句「未识别节点 X，按不影响产物处理」。写错比不写更糟——错误写入会让矩阵在别的档位上莫名失败。
