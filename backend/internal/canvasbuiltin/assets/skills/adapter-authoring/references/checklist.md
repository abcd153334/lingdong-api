# 提交前自检（逐条可 grep）

## A. 文件与 meta

1. 单文件 `.mjs`，没有任何 `import` / `require`。
2. `meta` 是纯字面量：无注释、无模板串、无展开、无变量。
3. 结尾 `}` 在第 0 列。
4. 字符串里没有撇号（`it's` 会让解析失败）。
5. `meta.id` == 文件名。
6. `meta.ops` == 所有方言 `ops` 的并集，且每个 op 都是合法 op 名。

## B. 方言

7. 至少一个方言；`id` 非空且包内唯一。
8. `family` 用 `custom`（除非你确实要内置解析器）。
9. 需要前缀时写 `pathPrefix`；需要复用协议时写 `delegate`。
10. `encoding` 只写生效维度（refs / count），不要指望它组装字段。
11. `traits` 不确定就不要写（它会被宿主读）。

## C. handlers

12. 每个声明的 op 都有同名 handler（`.` → `_`），或统一用 `invoke`。
13. `image_submit` 返回**数组**；其他返回对象。
14. 轮询四态齐全；未知状态按 `running`。
15. `status:'succeeded'` 一定带产物。
16. `taskId` 是非空字符串，且能自包含（跨进程只靠它）。
17. 轮询/取消每个 `await` 后判 `ctx.signal.aborted`。
18. 取消对 404/409 幂等。

## D. 请求

19. `body` 是 string / `{base64,mime}` / `{multipart}`。
20. JSON 请求显式 `content-type: application/json`。
21. `headers` 直接用 `ctx.config.headers`（不要自己拼 Bearer）。
22. 路径只写资源段；`/v1` 只在 origin 模式下写。
23. `pathPrefix` 自己拼（`ctx.url` 不加）。
24. 额外 CDN/OSS 域名写进 `meta.hosts`（精确 host）。
25. multipart 字段名与上游一致（含 `[]`、槽位名）。

## E. 产物与错误

26. 产物 URL 是 `http(s)` 绝对地址。
27. 短时效 URL 在拿到的那一轮就返回。
28. 失败带 `code` + `phase` + 原文；不吞错。
29. 429 只在明确配额时用 `QUOTA`。
30. 没有使用 `ctx.config.modelId` / `ctx.config.path`。

## 十种静默失败

| 写法 | 为什么会静默 |
|---|---|
| `body: { ... }` | 允许：宿主自动 JSON 序列化并补 content-type |
| `ctx.url('/v1/...')` + 默认 `openai_v1` | `/v1/v1` → 404，被当成“路径不存在” |
| 返回 `/files/a.png` | 旧版静默丢弃；现在报错 |
| `image_submit` 返回 `{images}` | 顶层不是数组 → 空产物 |
| 未知状态返回 `failed` | 抖动被判死，不会重试 |
| `taskId` 是对象/空串 | 轮询打 `/tasks/[object Object]` |
| 用 `ctx.config.modelId`（字段不存在） | undefined 进 body |
| 指望 `encoding.duration` 自动落位 | custom 下无人读 |
| handler 里自旋 | 120s 被杀 |
| 声明 `video.cancel` 以为省钱 | 多数厂商不发远端取消 |
