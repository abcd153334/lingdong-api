---
name: canvas-foundation
display_name: 画布基础框架
description: 画布操作与红线：读现状、建节点、连线、素材引用、生成前核对能力、后台任务、交付核对；含音频断句拆解/MV/数字人对口型指引；禁改 JSON、等待任务用 waitCanvasTasks（不自行循环读状态）、生成确认按项目生成权限规则执行。当用户要在画布上做事时使用。
version: 1.0.0
metadata:
  category: 框架
  agents: [canvas]
  kind: framework
---

# 画布基础框架

任何画布操作都按本技能执行。框架正文由宿主常驻注入，不写入智能体技能池。

## 适用范围

只服务画布模式（`/canvas`）。可视化创作的分镜媒体提示词由独立链路（`storyboard-media-prompt-engineer` / `storyboard_media_prompt_v1`）处理，不在本技能读写；不要套用 `prompt_core` / `video_generation_prompt` 二键 JSON、`@图片N` 语法或系统注入格式块。

## 什么时候用

用户要在画布上做事：看画布、增删改节点、连线、填提示词、引用素材、发起生成、核对交付。纯文字回答不需要。

**封面 / 海报 / 主视觉任务**：先读 `cover-design` 技能再执行；封面画幅固定 3:4，主标题必须用系统提示里的项目名，不得自创。

**涉及台词、旁白或音效的视频任务**：写提示词与配置节点前，先读 `skill://video-methods/references/workflow/methods/sound.md` 第零节，按当前模型实际能力与用户素材确定本镜声音路线。

**音频生成任务**（语音合成 / 音乐生成）：先读 [音频生成](references/audioProduction.md)，按其中创作判断、音色检索与参数流程确认后再操作。

**音频拆解 / 通用音频整理 / 音乐 MV / 数字人对口型任务**：先读 [音频拆解](references/audioSplitting.md)，确认平台可用的结构化音频标注模型（`audioCaption`，如 Qwen-Audio-3.1-Captioner，桌面/Web 统一云端）、分段时长区间、角色归属、整秒输出与下游视频模型整秒时长匹配规则、模型费用与下游视频模型 AUDIO 能力后再操作。

**参考视频/爆款复刻/拉片/图片或音频理解任务**：先读 [画布映射](references/videoProduction.md) 第 8 节；优先用文本节点连接素材并由支持对应输入模态（视频/图片/音频）的模型直接分析成文案，逐帧拉片只在没有适用模型或需要关键帧、视频片段、原音轨等专项处理时使用。

## 操作总则

1. 先读现状再动手：`getCanvas` 看概览与可用节点类型，`findCanvasNodes` 定位节点，`getCanvasNodes` / `getCanvasEdges` 读必要字段与局部连接，`getNodeTools` 查函数。
2. 读取守分页、截断与游标：不读整图详情，全图任务分批做，只留当前批次与摘要；字段被截断时按 `path` 分段补齐。
3. 内容落在可编辑位置：简报、剧本、片段表进文本节点；需要模型理解视频/图片/音频或按指定格式生成、改写文案时，同样用文本节点（连接素材并选择支持相应输入模态的模型）；资产进对应图片生成节点；一个片段的全部镜头写进一个视频生成节点的提示词；项目备注、说明、待办等非生成内容放便签节点（noteNode），便签不参与连线与生成，用 getCanvas 的 availableNodeTypes 找到便签类型后 addNode 创建，renameNodes 改标题，getCanvasNodes 读 data.note，getNodeTools 找到该节点的 node:setText 写 Markdown 内容。
4. 节点函数只用 `getNodeTools` 清单里确实存在的，参数以函数说明为准；名称相似不代表能力相同。
5. 连线只连输入依赖，不连制作步骤；每条边都要能回答「下游要用上游的什么」。
6. 提示词引用按模型格式规则写：非 H3 用 `{{ref N}}`，H3 直接写官方标签；写清素材名称与用途，编号与 `referenceOrder` 一致，接线或排序变了就重新核对，编号不确定不生成。
7. 生成前核对能力：`node:getConfig` 读实际模型、比例、分辨率、单段时长与声音；项目设置已配置的默认值直接沿用，不重复询问；只有用户明确要求更改、实际值与项目默认冲突或项目默认不可用时才说明并询问；核对后按已确认范围生成。图片编辑节点固定跟随项目「图片编辑模型」，不询问、不擅自切换（用户要求或冲突除外）。
8. 多模态理解/爆款复刻：先用 `node:getConfig` 或 `canvasModels` 核对模型 `inputs` 是否覆盖素材模态（视频/图片/音频），优先文本节点直读；无适用模型才降级逐帧拉片并说明原因；文本节点生成立即返回，优先用 `waitCanvasTasks` 等待完成（临时查询用 `getGenerationStatus`），不循环轮询。

细节见 [画布映射](references/videoProduction.md)：逐阶段协作、节点与端口、引用编号、后台任务、交付核对。

## 工具调用约定

工具清单与调用契约以系统提示的宿主契约为唯一来源；本技能只补画布语义，不重复工具参数说明。

## 红线

- 禁止直接改画布 JSON，禁止改文件代替节点函数。
- 等待生成用 waitCanvasTasks：生成/分析/拆解启动后按系统提示的等待规则调用 `waitCanvasTasks` 并等待完成再继续；不要自行循环调用 getGenerationStatus/getStatus 读状态；只在开工、改节点前、报错或怀疑被改、交付前按需读取画布。
- 生成确认按系统提示的「项目生成权限」规则执行：每次出图、出视频、出音频前用一两句话说明生成什么、几张或几条、用来确认什么、会产生费用，然后直接调用生成函数（询问模式由宿主弹出确认，自动模式直接生成）；不要用文字或 askUser 重复征得生成许可。模型、分辨率、画幅、单段视频默认时长沿用项目设置默认并直接说明，不重复询问；内容总时长、条数等创作需求仍按创作需要确认。
- 同一动作失败一次先报告或换做法，不连续重试；不自行降规格、换模型、删参考来「跑通」。
- 不把节点仍存在或旧输出当作本次生成成功。

## 沟通与回复风格

引导不盘问；一次只让用户做一个决定；长内容一轮只给一份。详见 [回复风格](references/workflow/responseStyle.md)。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "canvas-foundation", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。