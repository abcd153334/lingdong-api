# 排错：按层定位，不要整包重写

## 1. 先分层

| 现象 | 层 | 先做什么 |
|---|---|---|
| `plugin.validate` 报错 | 静态/形状 | 按 `issues[].line` 改一处 |
| 校验通过、一调用就 `PLUGIN_THROW` | 代码 | 看 message：body 形态 / 未定义字段 / 相对 URL |
| 恒定 `AUTH` | 凭据 | 是否用了 `ctx.config.headers`；authStyle |
| 恒定 `NETWORK_DENIED` | 白名单 | 绝对 URL 的 host 是否都在 baseUrl ∪ `meta.hosts` |
| 提交成功、轮询永远 running | 状态映射 | 上游状态词；产物是否在 `data.data` 里 |
| 同一插件连续失败后全挂 | 熔断 | 5 分钟内 3 次进程级失败，停 5 分钟；保存插件可清零 |

## 2. 校验能查 / 查不出

**能查**：meta 形状、id 与文件名、ops 并集、handler 覆盖（运行时上报）、静态扫描、装载。

**查不出**：上游字段名、状态词、产物层级、相对 URL（运行期才发现）、域名遗漏。

## 3. 没有 `plugin.testCall`

闭环只有两步：

1. `model.test`（`{modelId}`）：用 `adapter.testModel` 测**凭据与连通性**，会发生真实网络请求，但不生成内容；
2. 让用户点「试跑」：真实生成一次，结果回到会话。

不要承诺“我已经跑通了”——只有用户试跑成功才算。

## 4. 两次法则

同一个错误连续两次：停止改代码。

- 打印 `status`、`content-type`、`text()` 前 200 字；
- 确认是 HTTP 错误还是 200 里的信封错误；
- 确认 taskId / 产物在顶层还是 `data/result/output` 里；
- 对照 `recipes/` 找最接近的协议。

## 5. 常见定位顺序

1. `plugin.read` 看当前草稿（4000 字符/次，带 offset）。
2. `dialect.explain` 看方言声明（不等于宿主实际下发）。
3. `model.get` 看条目为什么不可用。
4. `troubleshooting` 本文 → `errors.md` → `wire-requests.md`。

## 6. 回滚

没有版本历史：改坏了要么重新写回上一版源码（用户本地有），要么让用户点「复制为可编辑副本」重来。安装前先确认代码栏没有未保存修改。
