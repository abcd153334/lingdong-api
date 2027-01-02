---
name: cover-design
display_name: 项目封面设计
description: "当用户要做/换/设为项目封面、封面图、海报或主视觉时使用；快速盘点画布素材并出图，画幅固定 3:4，主标题用画布项目名称。"
version: 1.1.0
metadata:
  agents: [canvas]
  kind: capability
---

# 项目封面设计

把画布素材变成项目封面：**一次盘点 → 快速设计 → 一次生成 → 等待完成 → 设封面**。

## 硬规则

- 画幅固定 **3:4（竖版）**。模型不支持 3:4 时取最接近的竖版比例，禁止改成横版。
- 主标题必须逐字使用系统提示「当前项目 → 名称」；项目名为空时先询问用户，**禁止自创片名**。
- 一轮完成盘点、创作、等待生成与设封面，禁止重复读取同一节点；生成后用 `waitCanvasTasks` 等待完成，不轮询。
- 双端一致：桌面与 Web 都可执行本流程。

## 一、一次盘点（最多 2 次读取）

1. `findCanvasNodes({ types: ['remote-imageNode', 'remote-imageGenerationNode'] })`
2. `getCanvasNodes({ nodeIds, fields: ['label', 'type', 'outputs', 'data'], dataKeys: ['prompt', 'model', 'ratio'] })`

- 可用素材：`IMAGE` 输出且 `value.url` 为 `assets/...`；图片节点透传时取 `references` 第 1 个。
- 不调用 `getCanvas`；视频、音频、文本、空输出不可作封面素材。

## 二、主素材

判定顺序：用户点名 > 项目名/剧情核心 > 画面主体 > 最新生成。主素材接到图片生成节点的第 1 个参考位。

## 三、已有图片直接设封面

用户说「就用这张 / 把这张设为封面」时：

1. 确认图片节点与当前显示图（透传时用 `references` 第 1 个）。
2. 调用 `setProjectCover({ nodeId })`。
3. 用返回的 `imagePath / aspectRatio` 告知已更新，结束。

不新建节点、不生成、不改提示词。

## 四、生成新封面（一次成型）

1. `addNode({ type: 'remote-imageGenerationNode', position })`，位置避开现有节点。
2. `connectNodes` 把主素材接到生成节点 `in` 端口第 1 位。
3. `node:getConfig` 读取模型与支持比例。
4. `node:setConfig({ ratio: '3:4' })`（不支持时取最接近的竖版）。
5. `node:setPrompt({ prompt })` 写入封面提示词。
6. 说明模型、比例、数量与费用，然后按系统提示的「项目生成权限」规则调用 `node:generateImage`（询问模式由宿主确认，自动模式直接生成）。
7. 用 `waitCanvasTasks` 等待生成完成（按预计耗时填写 intervalSec/timeoutSec），再继续设封面。

## 五、等待完成与收尾

1. 等待完成后用 `node:getGenerationStatus`（或 `waitCanvasTasks` 结果）确认状态。
2. `succeeded` → `setProjectCover({ nodeId })`，报告封面路径与画幅。
3. 失败 → 报告错误，不伪造；可改提示词后重新生成。

## 六、封面提示词（内联，不读 references）

五段式，纯中文连贯长句，禁止标签堆砌与剧照感：

1. **媒介**：30 字内点明「院线级商业电影海报 / 官方主视觉 Key Art，3:4 竖版」。
2. **主体与构图**：主素材名称 + 空间位置 + 动作/状态；次素材位置与关系。
3. **场景氛围**：环境、时间、天气、前后景层次与象征物。
4. **光影镜头**：光位、色温、明暗对比、焦段、景深、粒子/雨雪等特效。
5. **文字排版**：主标题逐字用项目名，描述字体风格、材质与位置；副标题可自拟但不得伪造事实。

## 禁止

- 直接修改画布 JSON 或 `thumbs/cover.json`。
- 把视频/音频当封面参考图。
- 自创片名、虚构素材或伪造生成结果。
- 反复读取同一节点、自行循环轮询生成状态（等待应使用 `waitCanvasTasks`）。
