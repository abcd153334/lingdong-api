# 时长：不设上限，别把帧当秒

## 铁律：`maxSec` 写 `null`（字段必填）

ComfyUI 没有「最长 N 秒」这种约束。能生成多久取决于用户的显存和模型窗口，
**不是图能告诉你的**。写死上限会让明明能出 30 秒的机器被产品卡住。

```json
{ "minSec": 1, "maxSec": null, "stepSec": 1, "snap": "up" }
```

- `minSec` 与 `maxSec` **两个字段都必须存在**；省略 `maxSec` 会被判 `BAD_PROFILE`。
- `minSec: 1` 是安全默认；只有图里**确实读到**下限事实才抬高。
- 图里确实有上限事实的唯一情形：生成节点上有 `max_seconds` 之类输入且是字面量。
  这时才写具体数字，并在 `warnings` 注明来源节点。

## 那个 `max(5, ...)` 里的 5 是帧

H3 系列最常见的链路：

```
PrimitiveFloat{value: 8}          ← 你要写的地方（秒）
  ↓ values.a
ComfyMathExpression{expression: "max(5, round(a * 24)) + (5 - (max(5, round(a * 24)) % 17)) % 17"}
  ↓
length                            ← 生成节点收帧数
```

| 片段 | 含义 |
|---|---|
| `round(a * 24)` | 秒 → 帧（24 fps） |
| `max(5, ...)` | **帧数下限 5 帧** ≈ 0.21 秒，不是 5 秒 |
| `(5 - (x % 17)) % 17` | 对齐到 `17k + 5` 网格（有的图会向下取，所以 1 秒出 22 帧） |

求值样本（宿主会给你同样的表，直接引用，不要自己心算）：

| 秒 | 帧 |
|---|---|
| 0.1 | 5（被 5 帧下限钳制） |
| 1 | 22 |
| 2 | 39 |
| 3 | 73 |
| 5 | 124 |
| 8 | 192 |
| 10 | 243 |
| 15 | 362 |
| 30 | 719 |
| 60 | 1433 |

所以：**看到 `max(5, ...)` 不要写 `minSec: 5`**——那是把 0.21 秒写成 5 秒。

## 四种链路怎么选

看生成节点的时长输入当前是什么：

| 图里的值 | 链路 | 写法 | transform |
|---|---|---|---|
| 数字（如 `192`） | 无，直接是帧 | `target` = 该键，`write: "set"` | `frames_from_sec` + `args` |
| `["138", 1]`，138 是公式节点 | 公式 → 原语 | `source` = 原语节点的秒键，`write: "setSource"` | `identity` |
| `["3892", 0]`，3892 是参数汇聚节点且自己收 `seconds` | 汇聚 | `source` = `3892.seconds`，`write: "setSource"` | `identity` |
| `["141", 0]`，141 是 `PrimitiveInt` 值 24 | 常量 | **这是 fps，不是时长**，别绑它 | — |

### 写法 1：生成节点直接收帧（字面量）

```json
{
  "from": "duration",
  "target": { "title": "生成节点", "input": "length" },
  "write": "set",
  "transform": "frames_from_sec",
  "args": { "fps": 24, "step": 17, "base": 5 }
}
```

`fps` / `step` / `base` **三个都必填**，没有默认值——缺一个就报 `BAD_PROFILE`。
理由是默认值会让「图里根本没有 fps 事实」的图也算出一个帧数，那是编的。

三个数的来源，按优先级：

1. 宿主的 `durationTrace.formula`（从表达式里抽出来的，可信）；
2. 事实清单的 `fpsCandidates`（图内整数原语，键名像 fps，且被公式引用）；
3. 都没有 → `ask_user`。

### 写法 2：汇聚节点收秒

```json
{
  "from": "duration",
  "target": { "title": "MiniMax H3 参考生成视频", "input": "length" },
  "write": "setSource",
  "source": { "title": "ZealmanH3素材选择", "input": "seconds" },
  "transform": "identity"
}
```

`target` 仍写生成节点的 `length`（它才是「时长」这个语义的归属），
但实际改的是汇聚节点的 `seconds`——写生成节点会断链。

### 写法 3：公式链路

```json
{
  "from": "duration",
  "target": { "title": "MiniMax H3 参考转视频", "input": "length" },
  "write": "setSource",
  "source": { "class_type": "PrimitiveFloat", "ordinal": 1, "input": "value" },
  "transform": "identity"
}
```

写**秒**到公式上游，`identity`。公式自己做了网格对齐，再套 `frames_from_sec` 就是二次换算。

### 写法 4：直接收秒

输入名 `seconds` / `duration` / `duration_sec`，`identity`（节点自己换算）。
目标可写就 `write: "set"`，是连线就 `setSource`。

## `stepSec` 取多少

- 公式是 `17k+5` 网格（24fps ≈ 0.71s 一档）：`stepSec: 1, snap: "up"` 就够——
  产品侧按秒收，图那边自己对齐。
- 图里是枚举时长（只接受 5/8/10）：用 `allowedSec: [5, 8, 10]`，不要同时给 `stepSec`。
- **不要**用 `stepSec: 0.71` 去「精确对齐」图内网格：界面上的时长步进会变成非整数，
  用户调不动。

## 易错点

| 现象 | 原因 |
|---|---|
| 出片时长是预期的 2 倍 | 秒链路上又用了 `frames_from_sec` |
| 差 1 帧、音画轻微不同步 | 直接把 `round(sec*24)` 写进 `length`，没走网格 |
| 改完 `length` 后预览帧数也变 | `length` 与 `preview_frames` 共用同一路输出，应该改上游 |
| 用户要 30 秒被拒 | `maxSec` 写了数字 |
| 提交报 `EXPR_UNSUPPORTED` | 把 `target` 写到了公式节点上（改了 `expression` 字符串） |
