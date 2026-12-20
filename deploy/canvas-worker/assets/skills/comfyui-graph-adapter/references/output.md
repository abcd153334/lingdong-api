# 产物：输出键与扩展名

`output` 描述「任务完成后从 `/history` 的哪里取文件」。

```json
{ "keys": ["gifs", "images"], "extensions": ["mp4"], "expectAudio": true }
```

| 字段 | 必填 | 说明 |
|---|---|---|
| `extensions` | **是** | 至少一个，不带点（`mp4`，不是 `.mp4`） |
| `keys` | 否 | `outputs[<nodeId>]` 的键名白名单。**留空 = 全部键都看**，只按扩展名筛 |
| `expectAudio` | 否 | 默认 `false`；置 `true` 后运行期会校验音轨 |

## 运行期怎么用它

1. 遍历 `history.outputs` 的每个 `(nodeId, key)`；
2. `keys` 非空时只保留命中的键；
3. 在保留下来的文件里找**扩展名**命中的第一个。

所以 `keys` 写窄了会漏（找不到 → `OUTPUT_NOT_FOUND`），写宽了只会慢一点。
**不确定时留空**比猜一个 `gifs` 更安全：至少不会因为「这个节点没有 gifs 键」而判定超时。

## 扩展名的来源

优先级：

1. 产物节点上有 `format` 输入，且值是 mime（含 `/`，如 `video/h264-mp4`）→ 取末段；
2. 产物节点 class 已知 → 按类名表；
3. 都不行 → 兜底并写 `warnings`。

类名表（与宿主实现一致）：

| class_type | 扩展名 |
|---|---|
| `SaveVideo` | `mp4` |
| `VHS_VideoCombine` | `mp4` |
| `CreateVideo` | `mp4` |
| `SaveImage` | `png` |
| `SaveAudio` | `flac` |

`format` 的值如果是 `"auto"` 这类**非 mime**字符串，**不能**当扩展名用——那会得到
`extensions: ["auto"]`，运行期永远匹配不到文件。这时按类名表走。

## 产物节点不透明时

```
产物节点 149：不透明（comfyui-videohelpersuite），接收 images+audio → 产物键名待真机确认
```

不透明节点丢了 `class_type`，键名拿不到。做法：

- `extensions` 按「收了 audio → 视频 → `mp4`」推断；
- `keys` **留空**；
- `warnings` 写「产物键名待真机核对」。

**不要**写 `keys: ["gifs", "images"]`——那是从「视频合成节点通常是 VHS」这条经验推出来的，
属于猜。留空时运行期按扩展名扫，一样能取到文件。

## `expectAudio`

`true` 的**唯一**判据：**产物节点自己**有 `audio` 输入且是连线（或产物不透明、同时收 `images`+`audio`）。

- 图里有 `LoadAudio`（参考音色）但产物节点没接音频 → 不要写 `true`。参考音频只影响生成，
  不代表成片带音轨；写 `true` 会让运行期音轨校验误报失败。
- 产物节点是 `*Output` 这类带 `filename_prefix` 的节点也算产物（结构判据，不看类名是否含 Save）。
`expectAudio: true` 而实际没有音轨，会让运行期的音轨校验误报失败。

## 反例

```json
// 错：VHS_VideoCombine 的 outputs 里没有 video 键 → 永远判定「还没出片」直到超时
{ "keys": ["video"], "extensions": ["mp4"] }
```

```json
// 错：扩展名写成 mime 或带点
{ "extensions": ["video/mp4"] }
{ "extensions": [".mp4"] }
```

```json
// 错：把 format 的 "auto" 当扩展名
{ "extensions": ["auto"] }
```
