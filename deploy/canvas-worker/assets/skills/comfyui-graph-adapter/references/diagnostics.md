# 按错误码修正

每次 `adapter.propose` / `adapter.patch` 之后，宿主会把编译矩阵的结果回灌给你：

```json
{
  "ok": false,
  "error": "bindings[1].target：目标节点上没有输入 prompt_typo；resolutionTiers[0].megapixels：最多两位小数",
  "data": {
    "summary": "矩阵 42 格，失败 3 格",
    "matrix": { "ok": false, "total": 42, "failures": [ { "mode": "multi_ref", "tier": "720p", "errorCode": "SLOT_OVERFLOW", "errorMessage": "…" } ] },
    "warnings": ["…"]
  }
}
```

只改**被点名**的位置，不要顺手改动已经通过的部分。

## 一、可改（应当重试）

| 码 | 含义 | 改法 |
|---|---|---|
| `BAD_PROFILE` | 字段缺失或取值非法（报错文本里有字段路径与实际值） | 按路径改；最常见是 `maxSec` 整条省略、`megapixels` 超两位小数、`modes` 写死了与 `requirements` 不一致 |
| `NODE_REF_AMBIGUOUS` | 标题重复或找不到节点 | 首尾帧改用 `linkOf`；其余用 `{class_type, ordinal}` |
| `NODE_MISSING` | 图里没有该节点 | `graph.query` 确认 class / 标题拼写 |
| `NODE_NOT_FOUND` | 该 `class_type` 在本机没装 | 去掉引用它的字段，`warnings` 说明缺什么 |
| `LINK_NOT_FOUND` | `linkOf` 指的那个输入当前没有连线 | `graph.query` 看该输入是不是已经变成字面量 → 改成 `write: "set"` |
| `LINK_WRITE_INPUT_UNKNOWN` | 上游节点没有可写的目标键 | 补 `linkOf.writeInput`，或改用直接 `source` 指向真实键 |
| `LOADER_INPUT_UNKNOWN` | loader 的文件参数名拿不到 | 填真实键名（`LoadImage → image`、`LoadAudio → audio`）；确实拿不到就 `ask_user`，不要编 |
| `SLOT_OVERFLOW` | 素材数超过有效容量 | 把 `max` 降到 `min(消费端, 生产端, maxCount)` |
| `SLOT_BELOW_MIN` | 素材数低于下限 | 降 `businessMin` / `requirements.min`，或说明该模式不适用 |
| `SLOT_CAPACITY_UNKNOWN` | 容量两侧都推不出来 | 写图内已出现的数量 + `warnings`；不要写 9 |
| `REQUIREMENT_MISMATCH` | 模式与 requirements / 绑定不一致 | 补或删 `requirements` 条目；检查 `mediaShape` 与 `firstFrame/lastFrame` 是否互斥 |
| `DURATION_OUT_OF_RANGE` | 时长超出 `minSec` / `allowedSec` | 检查 `minSec` 是否被误写成 5（公式里的 5 是帧） |
| `RESOLUTION_UNSUPPORTED` | 请求的分辨率该 profile 不支持 | 检查 `resolutionTiers` 是否漏了某个 `aspect`，或 `writes` 写错了节点 |
| `PROMPT_TAG_OUT_OF_RANGE` | 标签序号超出参考图数量 | 该模式 `refImages.max` 为 0 时**删掉 `tagImages`**（首尾帧图最常踩） |
| `TYPE_MISMATCH` | 写入值的类型与输入不符 | 数字输入别写字符串；combo 只能写图内出现过的选项串 |
| `REQUIRED_INPUT_MISSING` | 解析后的图缺必填输入 | 通常说明绑定写错了键，往上游找真实键 |
| `EXPR_UNSUPPORTED` | 公式超出白名单文法 | 说明你写到了公式节点上（改了 `expression`）→ 改到上游原语 |
| `EXPR_UNKNOWN_VARIABLE` | 公式变量名读不到 | 同上，别动公式节点 |
| `EXPR_DIVIDE_BY_ZERO` | 公式求值除零 | 图本身的问题，`warnings` 说明并保持原样 |
| `TOPOLOGY_MUTATED` | 改动超出允许范围 | 只允许 `produce.kind: "link"` 新建 loader；`write: "set"` 别覆盖连线 |
| `NOT_REJECTED` | 某个**应当被拒**的探针通过了 | 说明约束没声明（`max` 太大、`min` 太小），收紧它 |
| `HUB_STARVED` | 某节点要求素材但本次没有 | 先看它的**媒体输出有没有下游消费**：没人用就是参数节点，不该要求素材；下游只有 optional 帧也不该报。只有下游必需媒体依赖它时才补素材 |
| `MEDIA_WRITE_INPUT_UNKNOWN` | 首/尾帧/参考素材找不到可写键 | 看能力报告的素材槽：上游是 loader 就写文件参数；是 hub 就按「输出槽 → 第 n 个可写键」映射，如 `ref_image_0`；不要取第一个键 |
| `没有可写的首帧/尾帧输入` | binding 没落到模型帧输入，也没落到上游可写键 | 用 `adapter.patch` 把 target 改成 hub 的可写键（如 `ref_image_0`），或保留 `linkOf` 并写 `writeInput` |
| `UNEXPECTED` | 非预期异常（无错误码） | 先 `graph.query` 看该节点真实输入；仍不过就 `ask_user` 并贴出报错文本 |

## 二、不可改（不要重试，写进 warnings 说明）

| 码 | 含义 | 处理 |
|---|---|---|
| `DYNAMIC_COMBO_UNSUPPORTED` | 目标输入是 dynamic combo（键名运行期才确定） | 不要猜，改用其它输入并在 `warnings` 说明 |
| `GRAPH_INVALID` | 文件不是可用的 API 格式图 | 不属适配范围：说明「需要 API 格式导出」 |
| `INVALID_REQUEST` | 请求与 profile 的结构对不上 | 通常是 `writes` 指向了连线（`width` 是选择器输出）。改成写选择器，不是重试 |
| `OUTPUT_NOT_FOUND` | 该扩展名在产物里找不到 | 检查 `extensions` 是否写成 mime/带点；不清楚就把 `keys` 留空 |
| `MODE_UNSUPPORTED` | 请求的模式不在 `requirements` 里 | 该图确实做不到，删掉那个模式 |

## 三、`adapter.patch` 自己的错

| 报错 | 原因 | 改法 |
|---|---|---|
| `BASE_NOT_PATCHABLE` | 当前还没有任何方案可改 | 先用 `adapter.propose` 提交完整 profile，之后才能增量改 |
| `数组下标越界` | `/resolutionTiers/5/...` 超出实际条数 | 重新读一遍当前方案，按真实下标改；要加行就 `propose` 整份 |
| `path 非法` | path 不是以 `/` 开头 | 用 `/duration/maxSec` 这种形式，键里的 `/` 要转义成 `~1` |

## 四、三条纪律

1. **只改被点名的字段**：其它字段原样保留，避免把已通过的结构改坏。
2. **不要用 warnings 掩盖结构性错误**：warnings 是给人看的说明，不是免责声明。
   矩阵失败就是失败。
3. **同一个错误连续出现两次，换思路而不是改字**：说明你对图的理解错了。
   用 `graph.query` 重新确认，或 `ask_user`。宿主会在同一动作或同一错误连续重复时判定
   「无进展」并停止会话——那不是惩罚，是提醒你别再原地打转。

## 五、没有轮次上限，但有「无进展」判定

- 不限制你试多少次：改对了就过。
- 但**同一个动作签名连续重复**（例如反复提交同一份 patch），或**同一个错误连续重复**
  达到 3 次，会被判定为无进展而中止，终态标记 `stuck`，并保留最近一次已验证的方案。
- 所以节奏应该是：**看懂报错 → 查证 → 改一处 → 看结果**。不要靠反复重发碰运气。
