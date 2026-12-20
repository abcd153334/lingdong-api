# 提示词：写进哪个键，以及标签模板

提示词有两件事要定：**写到哪个节点的哪个键**（见 `control-surfaces.md` 第四节），
以及**要不要声明标签模板**（本文件）。

## 一、`prompt` 契约

```json
{ "rewrite": "passthrough", "legend": false }
```

| 字段 | 必填 | 规则 |
|---|---|---|
| `rewrite` | 是 | 适配时**只用 `passthrough`**（原样写入）。`canonical` 会按标签重排素材说明，`custom` 需要规则数组——两者都只给产品内置模板用 |
| `legend` | 否 | 是否在末尾追加「素材说明」段。适配时一律 `false` |
| `tagImages` | 否 | 图片标签模板，占位符 `{i}`（**1 基**） |
| `tagAudios` | 否 | 音频标签模板，占位符 `{j}`（**1 基**） |

## 二、标签模板什么时候写、什么时候不写

很多 H3 模板用编号标签在提示词里指代素材：

```
subject_definitions:
<Subject 1> is the young woman in <Picture 1>, with long black hair …
```

### 判定规则（按顺序）

1. **先看模式**：`requirements.<mode>.refImages.max > 0` 才有资格声明 `tagImages`。
2. 再看文本：提示词里真的出现 `<Picture 1>` / `<Image 1>` / `<Subject 1>` → `tagImages` 写
   对应前缀 + `{i}`，例如 `"<Picture {i}>"`。
3. 出现 `<Audio 1>` / `<Voice 1>` → `tagAudios` 写前缀 + `{j}`，例如 `"<Audio {j}>"`。
4. 文本里没有标签 → 都不要写。

**第 1 条是硬门槛，顺序不能反。** 首尾帧图（`mediaShape: "first_frame"`）里
`<Picture 1>` / `<Picture 2>` 常指**首帧 / 尾帧**，而这类图的 `refImages.max` 是 `0`。
一看到标签就声明 `tagImages`，运行期会按参考图序号重写提示词，把首尾帧引用改成越界序号，
提交时被 `PROMPT_TAG_OUT_OF_RANGE` 拒。

一句话：**判据是「这个模式真的能收参考图吗」，不是「文本里有没有标签」。**

### 例

`multi_ref`，`refImages.max = 6`，提示词里有 `<Picture 1>`…`<Picture 3>`：

```json
{ "rewrite": "passthrough", "tagImages": "<Picture {i}>", "legend": false }
```

`first_last_frame`，`refImages.max = 0`，提示词里也有 `<Picture 1>`：

```json
{ "rewrite": "passthrough", "legend": false }
```

`text_only`，没有标签：同上。

## 三、只写标签模板，不要输出提示词

`profile.prompt` 描述的是「怎么写进去」，不是内容本身。不要把用户图里的提示词原文抄进 profile：
它会被整段打进产物文件，也可能包含用户私有的设定。

## 四、提示词写回点的选择

| 生成节点的 `prompt` 当前值 | 写法 |
|---|---|
| 字符串字面量（图里已经写死一段） | `write: "set"`，`target` = 生成节点 `prompt` |
| 连线 → 文本节点 | `write: "setSource"`，`source` = 文本节点上存文本的键 |
| 连线 → 参数汇聚节点 | `write: "setSource"`，`source` = 汇聚节点的 `prompt` |

注意 `source.input` 常常**不等于** `target.input`：

```
- 节点 151 PrimitiveStringMultiline.value · "Input Text (Prompt)"
    写入到 153.MiniMaxH3ReferenceToVideo.prompt
```

这里 `source.input` 是 `value`（151 上的真实键名），`target.input` 才是 `prompt`。

## 五、反例

```json
// 错：首尾帧图声明了图片标签（refImages 为 0，运行期会越界改写）
{ "mediaShape": "first_frame", "refImages": { "min": 0, "max": 0 } }
{ "rewrite": "passthrough", "tagImages": "<Picture {i}>" }
```

```json
// 错：占位符写成表达式，或把下标基准写死
{ "tagImages": "<Picture {i+1}>" }
{ "tagImages": "<Picture 1>" }
```

占位符只能是 `{i}`（图片）/ `{j}`（音频）。起始值由运行期决定，不要自己加偏移，
也不要把某个具体序号写死——那样每一路素材都会被写成「第 1 张」。

```json
// 错：把提示词原文塞进 profile（这不是合法字段，写了会被丢弃，内容却已经外发）
{ "rewrite": "passthrough", "defaultText": "a cat walking on the moon ..." }
```
