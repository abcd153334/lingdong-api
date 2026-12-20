# 版本与节点包差异：为什么不能硬编码枚举

读这份文档的时机：你要往 profile 里写一个字符串枚举（`sampler_name` / `scheduler` / `ckpt_name` / `aspect_ratio` / `resolution` 之类的字面量）。

## 一、四类会变的东西

| 类别 | 为什么会变 | 表现 |
|---|---|---|
| **采样器 / 调度器 combo** | ComfyUI 版本升级会新增或重命名 | `dpmpp_2m` 在旧版没有；某些自定义采样器包会加前缀 |
| **模型名 combo** | 用户本机 `models/` 目录不同 | `wan2.1_t2v_14B_fp16.safetensors` 只在装了该权重时存在 |
| **画幅 / 分辨率枚举** | 由具体工作流作者定义 | 有的图接受 `16:9`，有的接受 `16x9`，有的接受 `"1280x720"` |
| **自定义节点类名** | 第三方包命名风格不同 | `WanVideoSampler` / `WanVideoSamplerAdvanced` / `WanVideo_Sampler` 都出现过 |

## 二、三条硬规则

**1. 枚举值只能来自三个来源，按可信度排序**

1. `object_info`（`/object_info` 的真实响应）：它是本机当前版本的权威；
2. 图内已有值（facts 里该输入的 `scalar`）：它是「用户实际跑通过」的证明；
3. 推导出的归一值（例如 `resolution-reference.ts` 的实测表）：**只在 1、2 都没有时使用，并在 `warnings` 里标注「按归一值回写，真机可能要求完整枚举串」**。

**2. 绝不凭印象拼字符串**

`"16:9"` 与 `"16：9"`（全角冒号）、`"euler"` 与 `"euler_ancestral"`、`"720p"` 与 `"1280x720"` 在服务端是完全不同的值。写错不会在矩阵里报「拼写错误」，只会报「invalid value」或直接不生效。

**3. `object_info` 不可达时必须显式降级**

会话启动时如果没取到 `/object_info`，事实清单会标「已降级」。此时：

- 容量（能接几张图 / 几个音频）只能按图内推断，**推断值要写进 `warnings`**；
- combo 候选无法校验，**不要写任何「看起来对」的枚举**，优先复用图内已有值；
- 提交期会更严（服务端按真实 object_info 校验），所以宁可声明窄一点。

## 三、新增节点包时的自检

如果你的图里有不认识的节点族（Wan / Hunyuan / LTX / CogVideo / AnimateDiff 等）：

1. 先用 `graph.query` 看它的输入输出，确认它是不是「生成节点」（输出 LATENT / 视频）。
2. 再对照 `node-families.md` 判断它属于哪一类（生成 / 加载 / 条件 / 后处理）。
3. **不确定就不要声明**：在 `warnings` 里写「未识别节点 X，未纳入控制面」。

## 四、一个具体例子

同一份 Wan 2.1 工作流，在两台机器上：

- A 机 ComfyUI 0.3.x：`sampler_name` 候选只有 `uni_pc`、`euler`；
- B 机 0.3.30 + 新版节点包：候选多了 `dpmpp_2m_sde_gpu`。

如果 profile 里硬编码 `dpmpp_2m_sde_gpu`：

- 在 A 机上提交被拒（invalid value），矩阵却可能因为「正好没测到那一档」而全绿；
- 用户看到的是「配置文件说支持，一提交就报错」，且现场没有任何线索。

正确做法：**profile 不写 `sampler_name`**（它本来就不该由 profile 控制，见 `sampling-params.md`），让图里的原值生效。
