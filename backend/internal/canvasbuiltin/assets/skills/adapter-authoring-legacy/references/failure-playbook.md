# 失败排查顺序（照这个走，别跳步）

## 0. 先分清是哪一层

| 现象 | 层 | 先查 |
|---|---|---|
| `plugin.validate` 就报错 | 静态 | `issues[].line`，按行改 |
| 校验通过、一调用就 `TIMEOUT` | 请求装配 | `body` 是否是 string / `{base64}` / `{multipart}` |
| 一调用就 `PLUGIN_THROW` | 插件代码 | 堆栈首行；`ctx.*` 是否用了不存在的字段 |
| 恒 `AUTH` | 凭据 | `ctx.config.headers` 是否原样带上；authStyle |
| 恒 `NETWORK_DENIED` | 白名单 | 绝对 URL 的 host 是否都在 `baseUrl host ∪ meta.hosts` |
| 提交成功、轮询永远 running | 状态映射 | 上游状态词表；产物键名层级 |
| 偶发失败、连续失败后全挂 | 熔断 | 5 分钟内 3 次失败会暂停 5 分钟 |

## 1. 读，不要猜

- `plugin.read` 看当前草稿（4000 字符/次，带 offset）。
- `dialect.explain` 看这条方言实际会下发哪些键；不要假设 `resolved` 有 `prompt`。
- `model.get` 看条目为什么不可用（厂商停用 / 方言缺失 / 能力块缺失）。

## 2. 一次只改一处

改完立刻 `plugin.validate`。两处一起改，出错时无法判断是哪处。

## 3. 先 dry 再 live

- 先用 `plugin.testCall` 的 `dry` 看装配出的 `url/method/bodyShape`；
- 再让用户点"试跑"做一次真实调用（`live`，可能计费）。

## 4. 两次法则

同一个错误连续出现两次，停止改代码，回去读上游文档/响应原文：

- 打印 `res.status`、`res.text()` 前 200 字；
- 确认上游是"HTTP 错误"还是"200 里带错误码"；
- 确认 taskId 是顶层还是嵌在 `data/result/output` 里。

## 5. 回滚

改坏了先 `plugin.install` 回上一个可信版本（内置包随时可回退），不要在坏包上继续叠补丁。
