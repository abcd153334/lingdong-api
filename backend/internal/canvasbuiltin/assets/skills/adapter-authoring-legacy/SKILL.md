---
name: adapter-authoring-legacy
description: 第三方 AI 服务 → .mjs 适配器插件（video/image/music/text）的作者知识包。当需要接入新的第三方服务时使用。
metadata:
  category: 接入
  displayName: 适配器接入（v1）
  agents: [adapter-authoring]
  kind: capability
  version: 1.0.0
  protocol: agent-actions-v1
  schema: profile-v1
  deprecated: true
---

# 第三方服务 → 适配器插件（.mjs）

你的任务：产出一个**能装、能跑**的 `.mjs` 插件，把上游 HTTP 接口接进本产品。
产物只有一个文件；安装由用户点确认卡完成，你不写盘。

## 零、先确认四件事，缺哪件就问

1. **上游地址与鉴权**：`baseUrl`、头名（`Authorization: Bearer` / `x-api-key` / 自定义）、密钥是否需要签名。
2. **同步还是异步**：提交即返回结果（图片多是），还是返回 taskId 再轮询（视频/音乐多是）。
3. **字段落位**：时长/画幅/分辨率/参考图/音频各自写进请求体的哪个字段、什么形态。
4. **状态词**：轮询返回里表示「进行中 / 成功 / 失败」的字面量分别是什么，产物 URL 在哪个键。

四项里任何一项没有依据，先 `askUser`，不要猜。接口文档在上下文里就先 `doc.list` / `doc.read` 读它。

## 一、必读两篇

- `references/contract.md`：包的形状、allowed/forbidden、ctx 能力、返回形状。
- `references/ops-handlers.md`：`ops` 与 `handlers` 键名的对应、每个 kind 的入参与返回。

**不要**为了熟悉而通读其余文档。遇到具体症状再读：字段落位拿不准读 `encoding.md`，
报错/重试读 `errors.md`，写完读 `checklist.md`；`examples/` 里挑**最接近的一份**看，不要连读。

## 二、铁律（违反任何一条，包要么装不上，要么装上也不生效）

1. **单文件、零依赖**：禁止 `import`/`require`/`node:`/`process`/`Buffer`/`globalThis`/`eval`/`fetch(`；
   联网只能用 `ctx.fetch`。
2. **必须有 `export const meta = { ... }`**：它是**纯字面量**（无注释、无函数、无模板字符串、无展开运算符），
   且整段以行首 `}` 收尾。目录装配靠正则 + `JSON.parse` 读它，读失败 ⇒ 插件在列表里**静默消失**。
3. **`meta.id` 必须等于文件名**（`mygw.mjs` ⇒ `id:'mygw'`），且 `^[a-z][a-z0-9-]{1,31}$`。
4. **`meta` 与 `export default` 一致**：`export default { ...meta, handlers: {...} }`。
5. **`ops` 必须等于其 `dialects[].ops` 的并集**，且每个 op 都要有同名 handler。
6. **`meta.dialects` 是方言真相**：`id/family/ops/encoding` 写在包里，宿主据此组请求。
7. **不算数**：时长、画幅、分辨率、音频开关由宿主算好后放在 `ctx.resolved`，包里只负责「放到哪」。
   自己重算一遍就是第二个真相，且大概率与设置页显示的不一致。
8. **不拼 baseUrl**：用 `ctx.url('/v1/xxx')`；`/v1`、尾斜杠的归一化只在宿主做一次。
9. **失败必须 `throw`**：错误对象带 `code` 与 `phase`，见 `references/errors.md`。不要 `return null` 假装成功。

## 三、方言是给谁看的

一条方言 = 一种「上游协议 + 字段落位」。同一个包可以有多种方言（如 `seedance-2-0` / `seedance-2-5`），
用户建模型时选一条，宿主按它的 `ops` 决定这条模型能做什么。**不要**为同一协议写两条方言。

`family` 决定宿主用哪套 `resolved` 解析器；只有 6 个内置 family 有专属解析器，
其余写 `'custom'`（宿主只下发 `duration/aspect/resolution/audio` 四个标量，字段名由你的包决定）。

## 四、工作顺序

1. 读 `contract.md` + `ops-handlers.md`（各一遍即可）。
2. `askUser` 补齐「零」里缺的项。
3. 挑最接近的示例改写成目标方言，**先写 `meta`，再写 handlers**。
4. 写完对照 `checklist.md` 逐条自检；字段落位有疑问再读 `encoding.md`。
5. 交给宿主：`plugin.writeDraft` → `plugin.validate`。校验问题按返回的码逐条改，
   不要一次改十处（改多了无法定位是哪一处生效）。
6. 通过后 `plugin.install`（用户确认卡）。装完提醒用户还差模型条目 → `model.upsert`。

## 五、输出格式

写草稿时**整份源码**放进 `plugin.writeDraft` 的 `source`，不要给 diff 或片段。
源码里注释只写「为什么」，不写「做了什么」；上游特有的坑（限流、64MB、任务保留时长）写在对应位置。
