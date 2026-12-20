# 错误码 → 改哪一行

> 先看码，再改一处；不要整包重写。

## `plugin.*` 工具返回的错误

| code | 含义 | 先改什么 |
|---|---|---|
| `E_SCAN` | 静态扫描命中（见 `issues[].line`） | 按行删 `import` / `process` / `Buffer(` / 裸 `fetch(` |
| `E_NO_DEFAULT` | 没有 `export default { ... }` | 补默认导出 |
| `E_ID_MISMATCH` | meta.id ≠ 文件名 | 改文件名或 meta.id，二者必须一致 |
| `E_LOAD_FAILED` | 装载抛错 | 看 `descriptorIssues` 的首行；常见是顶层代码访问了不存在的变量 |
| `E_LOAD_TIMEOUT` | 装载 > 5 s | 删掉顶层网络请求 / 大循环 |
| `E_TOO_LARGE` | 源码 > 2 MB | 拆文件（一个包只做一类能力） |
| `E_BINARY` | 源码像二进制 | 确认是 UTF-8 文本 |
| `E_CONFLICT` | 草稿基线过期（用户保存过） | 重新 `plugin.read` 后再改 |
| `E_READONLY_BUILTIN` | 内置只读 | 让用户先"复制为可编辑副本" |
| `E_IN_USE` | 模型仍引用该适配器 | 先改/删模型条目 |

## 运行期错误（`fail(message, code, phase)`）

| code | 什么时候用 | 常见错因 |
|---|---|---|
| `AUTH` | 401/403，或响应里明确"密钥无效" | header 没带 `ctx.config.headers`；authStyle 选错 |
| `QUOTA` | 402/429 且响应明确是配额/余额 | 把限流 429 也当配额（见下） |
| `MODEL` | 400 且响应指明型号/参数不支持 | `input.model` 传了产品名而不是上游标识 |
| `PROVIDER` | 5xx、响应不可解析、状态未知 | 把"200 里带错误"当成功 |
| `TIMEOUT` | 上游迟迟不回 | 在 handler 里自旋（应该交给宿主轮询） |
| `ABORTED` | `ctx.signal` 已取消 | 取消后仍继续发请求 |
| `PLUGIN_THROW` | 插件自身 bug（类型错误、undefined） | `body` 传了普通对象；`taskId` 拼错 |

## 宿主网络层（会以 `PLUGIN_THROW` 形式出现，消息里带原因）

| 现象 | 原因 | 改法 |
|---|---|---|
| `NETWORK_DENIED` | 域名不在白名单 | 把 CDN/对象存储 host 写进 `meta.hosts`（精确 host） |
| `NETWORK_FAILED` | DNS/TLS/连接失败 | 检查 baseUrl 协议与端口 |
| `TOO_LARGE` | 请求 > 20 MB / 响应 > 40 MB | 改用 URL，或降低分辨率/张数 |
| `TIMEOUT` | 单次 fetch 超预算 | 缩小请求，或让用户调大超时 |

## 两条易错规则

1. **429**：响应体写明配额/余额 → `QUOTA`；否则按 `PROVIDER`（限流不是配额）。
2. **未知轮询状态**：视频/音乐 → 当作 `running` 继续（网络抖动不该判死）；取消 → 未知状态按 `PROVIDER` 抛错。
