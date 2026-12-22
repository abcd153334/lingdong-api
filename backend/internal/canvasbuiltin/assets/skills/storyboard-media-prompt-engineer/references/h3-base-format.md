# MiniMax H3 基础模式（T2VA / I2VA / FL2VA / L2VA）三字段写法

对标依据：官方指令提炼存档 `references/h3-official-source.md`（不进 runtime，仅维护时对标核对；与系统机器注入冲突处一律以系统注入为准）。

**规则的唯一权威在代码**：`packages/shared/src/video/video-prompt-format.ts`
（段名与首行对齐指令都由它产出，段名清单的单一数据源是
该文件的段名常量数组 `H3_BASE_SECTION_TITLES`）。
本文件只说明「每段该写什么」与「首行写什么」。

> 判族（母本见 `rules-core.md` §三判族规范文本）：注入块有 `格式族：h3_base` 标记行时适用本文件；
> 标记行缺失时按块内「目标格式族：MiniMax H3 …」描述行兜底；仍无法判族 → 按中文三段族写并禁用 H3 段名与标记。
> `格式族：h3_ref2va` 时读 `h3-ref2va-format.md`；没有块时读 `video-template.md`。

## 一、什么时候用它

系统注入了【视频提示词格式（本镜必须遵守）】块，且块内 `格式族：h3_base` 时用它。
（= 目标模型为 MiniMax H3，且本镜是**文生视频**、**首尾帧**，或走 ComfyUI 首帧工作流的**单图无参考音色**；
AutoDL / Grsai 通道的单图无参考音色也走 Ref2VA，不在此列。不同接入通道的判族细节见 `rules-core.md` §六通道差异声明，判族唯一依据是注入块标记行。）

| 子模式 | 中文 | 本产品何时出现 |
|--------|------|----------------|
| `T2VA` | 文生视频 | 「文生视频」任务 |
| `I2VA` | 图生视频（首帧） | ComfyUI 首帧工作流的「单图 · 仅视频 / 图+视频」且**没有**参考音色 |
| `FL2VA` | 首尾帧 | 「首尾帧」任务 |
| `L2VA` | 尾帧结尾 | 本产品无对应管线（只定义、不产出） |

**基础三字段族没有任何音频参考机制**：所以一旦本镜有参考音色，族就会变成 Ref2VA（见 `rules-core.md` §六）。
本文件里不会出现 `<Audio N>`。

## 二、最终结构

```text
{首行对齐指令 —— 仅 I2VA / FL2VA / L2VA 有；T2VA 直接从第 1 段开始}

integrated_multimodal_description: {主体}

overall_soundscape: {全片环境声与物理声}

non_diegetic_music: {观众专属配乐，或 N/A}
```

- **段名与正文写在**同一行 **、以英文冒号起头**（`段名: 正文`）；段与段之间空一行。
- **正文一律用英文**，只有台词、歌词与画面可见文字保留原文。
- 首行对齐指令必须是整篇的**第一行**，其后空一行再写三字段。

### 首行对齐指令（以系统注入为准）

> **【强制】T2VA 没有对齐指令。** 文生视频任务直接从 `integrated_multimodal_description:` 起笔，
> **首行绝不允许出现** `For the target video` 或 `How the reference pictures align` 任何对齐字面。
> 对齐指令只属于「有参考图」的 I2VA / FL2VA / L2VA 三个子模式。

**权属（唯一来源）**：对齐指令由系统产出并注入——注入块中「首行必须是对齐指令（原样保留，系统会按本镜时长校正时间戳）：」行冒号后的**完整字面**是唯一来源，逐字照抄、原样保留；系统提交前还会用它整块替换正文前导块，但这**不是**自行改写的许可。本文档下列四条模板仅作形态核对，不作为字面来源。

各子模式形态互不通用：只准照抄注入块给出的本子模式那一行，其它子模式的对齐字面一律禁止。

**T2VA（无对齐指令，正面示例）**：

```text
integrated_multimodal_description: [Shot 1] Live-action, cinematic, a medium-wide shot frames...
```

**I2VA（本子模式专用，其它子模式禁止照抄）**：

```text
For the target video, at 0.00 seconds into the target video, <Picture 1> (from [Shot 1]) is fully referenced.
```

**FL2VA**（`{S.SS}` = 本镜成片时长，保留两位小数；`N` = 实际末镜号；本子模式专用）：

```text
How the reference pictures align with the target video — Picture 1 (from Shot 1) aligns with the 0.00-second mark of the target video; Picture 2 (from Shot N) aligns with the {S.SS}-second mark of the target video.
```

**L2VA**（本产品不产出，仅备查；`{S.SS}` = 成片时长；`N` = 实际末镜号）：

```text
How the reference pictures align with the target video — <Picture 1> (from [Shot N]) aligns with the {S.SS}-second mark of the target video.
```

- `<Picture 1>` / `Picture 1` 恒指首帧参考图，`Picture 2` 恒指尾帧参考图。
- **字面差异注意**：FL2VA 用不带尖括号的 `Picture 1` / `Picture 2`，I2VA / L2VA 用带尖括号的 `<Picture 1>`——逐字照抄注入块字面，不要自行统一。
- 时间戳由系统按本镜时长（两位小数）产出与校正；不要自己改数字。

## 三、三段各写什么

### 1. `integrated_multimodal_description`（主体）

沿时间线写画面、动作、镜头、说话人、台词、歌唱与画内声音。每个细节都要对应「看得见或听得见」的东西：
画面风格、初始构图、主体外观与位置、场景与关键道具、动作与反应、镜头变化、语言与同步的画内声音。

- 在 `[Shot 1]` 开头先交代整体风格与初始构图。常用风格：`Cinematic`、`live-action`、`2D-animated`、`3D CG`、`claymation`、`watercolor`、`vintage film`。
  关键帧类任务从参考图推导风格；T2VA 从用户文本里选。注入事实指定了风格词（水墨、赛博朋克、定格动画等）必须用它，不要改回默认 cinematic realistic。

```text
[Shot 1] Live-action, cinematic, a medium-wide shot frames...
```

- 每个镜头至少写清七件事：构图/景别、主体外观与在画面中的位置、环境与光线、动作与状态、运镜（类型、幅度、速度）、当前声音、参考内容具体在哪里生效。重要主体第一次清楚出场时，把外观落到这个镜头的可见画面里（位置 + 当前动作）。
- **镜数与时长**：系统注入的镜头分段骨架与时长分段事实优先，镜序与切点按事实写，切点必须严格小于本镜时长。事实未给分段时按官方兜底（含 `[Shot 1]`，既是上限也是下限）：4.0–6.0 秒最多 1–2 镜；7.0–10.0 秒最多 2–3 镜；11.0–15.0 秒最多 3–5 镜。事实已给出 N 镜时按镜数反推总时长（1 镜 → 4.0–6.0 秒；2 镜 → 5.0–6.0 秒；3 镜 → 7.0–10.0 秒；4 镜 → 12.0–15.0 秒；5 镜 → 13.0–15.0 秒），分镜与对白完整性是硬约束，不得删镜、并镜、跳号或吞掉后镜对白。
- **同框调度**：多主体/多参考在短片（尤其 4–6 秒）用前景/中景/后景放进同一画面互动，禁止一人一镜、一参考一镜的孤立幻灯片；一条连贯运镜（Tracking Shot、Pan、Push In）可以在同一镜里带出全部参考。
- **镜头衔接**：切镜后先写 0.3–0.5 秒微动作缓冲（转头、停顿、对视、换气、落步）再触发台词，禁止 `[Shot N]` 一开场就 `<d>`；上一镜的动作或视线落点直接作为下一镜的起幅焦点；台词出来前的铺垫声写进 `overall_soundscape`（J-Cut / L-Cut）。
- **篇幅**：生成类任务通常 **350–500 英文词**；台词密集时以塞满完整台词时间线为优先，不硬凑词数。
  单镜**不**因为只有一个镜头就自动变短，按信息量分配细节。自然语速约每秒 2.5 个英文词，不要把时长塞满对白；
  台词密集时可按分镜反推拉长总时长，不得为凑时长删对白、删分镜。避免写成剧情梗概。

#### 镜头与剪辑

- `[Shot 1]` 是首镜，**不加时间戳**。后续镜头写 `[Shot N] At MM:SS.mmm, …`，剪辑时间严格递增且落在时长内。

```text
[Shot 2] At 00:03.500, the camera cuts to...
```

- 普通剪辑用 `the camera cuts to` / `the shot cuts to` / `the shot transitions to` / `the shot changes to` / `the shot switches to`。
  注入事实明确要求时才用叠化、淡入淡出、划像。剪辑应带来主体/空间/状态/视角/时间的新信息；只改景别或轻微角度时优先用运镜。

#### 运镜：类型 + 幅度 + 速度

完整的运镜表达有三个维度：**类型**（怎么动）、**幅度**（构图变化范围）、**速度**（变化节奏）。
只有需要强调时才写幅度与速度；中等幅度、常规速度通常省略。

| 维度 | 可用表达 |
|------|----------|
| 类型 | `Zoom In / Zoom Out`（变焦，机身不动） |
| 类型 | `Push In / Pull Out`（机身前后移动） |
| 类型 | `Pan Left / Pan Right`（机身不动，镜头水平摇） |
| 类型 | `Truck Left / Truck Right`（机身水平横移） |
| 类型 | `Tilt Up / Tilt Down`（机身不动，镜头垂直摇） |
| 类型 | `Pedestal Up / Pedestal Down`（整机升降） |
| 类型 | `Arc Shot`（绕主体弧线移动） |
| 类型 | `Tracking Shot`（跟随移动主体） |
| 类型 | `Static Shot`（机位与镜头都不动） |
| 类型 | `Shake Slightly / Shake Strongly`（轻微 / 强烈抖动） |
| 类型 | `POV`（主体主观视角） |
| 类型 | `Roll Clockwise / Roll Counterclockwise`（绕镜头轴滚转） |
| 幅度 | `with small amplitude` / `with large amplitude` |
| 速度 | `at slow speed` / `at fast speed` |

运镜要写成镜头里的自然英文动作，**不要**堆在句尾当标签：

```text
The camera pushes in with small amplitude at slow speed toward the folded letter in her hands.
The camera pans right with large amplitude at fast speed, revealing the open doorway.
The camera holds a static shot as the runner exits the frame.
```

#### 说话人、台词与歌唱

- 说话/歌唱/画外发声的源一律给稳定编号 `(S1)`、`(S2)`，**按成片实际发声顺序一次性分配**；同一发声源全程复用同一编号；从不发声的角色不编号。
- 多人齐声/合唱写复合编号：`(S1,S2)`；同一句只写一个 `<d>`，细则见 `audio-system.md` §九。
- 说话人**首次出现**时，用画面与声音线索把身份立稳（角色类型、年龄、性别、是否在画面内、音高、音色、语速、口音）。
- **说话人的身份描述、编号、动作与表达方式写在 `<d>` 外面**；`<d>` 里**只放语言标签与用户提供的原话**。

```text
The young woman with a quiet, breathy voice (S1) says: <d>[English] I get off at the next station.</d>
The two children (S1,S2) shout together, <d>[English] Wait for us!</d>
```

- Language 用**英文语言全称**（Chinese / English / Korean / Japanese），禁止 `zh`、`en`、`ja`、`ko`、`zh-CN`。
- delivery（语气、音量、情绪）写在 `<d>` 外、发声动词后：`says in a low whisper` / `says, raising her voice` / `says with a trembling tone`；事实明示「喊 / 吼」可用 `shouts`。
- 台词必须**逐字保留原词**，不翻译、不改写；标点按官方规范化到 `, . ? !`、句末用 `.`/`?`/`!`，去掉重复波浪号、表情、装饰符号（只规范标点，不改词；见 `rules-core.md` §一点五）。每句台词**恰好一次**，且**必须落在其对应动作发生的 `[Shot N] At MM:SS.mmm` 时间点内**，禁止在正文末尾集中堆砌。本产品成片台词只能取自【台词事实】表，表里标「本镜无台词」时不得出现任何 `<d>` 台词。每镜尽量一句；台词事实给同一镜多句时合并进同一 `<d>`，不得删句或改写。
- **画外音与开口判定**按 `audio-system.md` §九判定表执行（唯一权威）：注入事实未明示时一律默认开口 `says`，禁止把普通对白写成画外音或加闭嘴描述。只有事实明示旁白/解说/内心独白，或说话人确定不在画面内时，才按 §九对应行写：

```text
<Subject 1> (S1) says off-screen, <d>[Chinese] 师姐，我们就快要到了。</d>
The man (S1) says in an off-screen voiceover, while their lips remain completely closed, <d>[English] I still remember that road.</d>
a male narrator (S4) says in an off-screen voiceover, <d>[English] The story begins here.</d>
```

- `says off-screen`：说话人不在画面内；`while their lips remain completely closed` 仅限事实明示内心独白/思维配音/闭口配音；`narrator (Sx)` 旁白不带闭嘴描述。闭口配音模式下禁止 `shouts` / `yells` / `screams` 等张嘴动词。
- **台词跨剪辑**：在两端连接点写 `<scenetrans>`，并明说音频跨剪连续（`continues seamlessly across the cut` / `continues uninterrupted into the next shot` / `carries over from the previous shot` / `remains audible across the transition`）；注入事实里已有的 `<scenetrans>` / `<cutoff>` 原样保留在同一位置。
- **语音被片尾截断**：用 `<cutoff>`。

#### 屏显文字

画面里真实可见的横幅、招牌、标签、字幕牌、霓虹文字，用**英文双引号**包住并保留原文，不翻译：

```text
A red neon sign reading "营业中" glows above the doorway.
```

### 2. `overall_soundscape`

英文 **1–4 句**、一段连续文字，概述全片的环境声、物理动作声与非语言人声（风、雨、车流、脚步、衣物摩擦、撞击、呼吸、笑声、喘息）。
**不要在这里重复**已写在第 1 段的对白、歌唱与画内音乐。台词出来前的铺垫声（脚步、开门、风雪、布料）写进本段，不要只在对白当下才出现声音（J-Cut / L-Cut）。只有用户明确要求全程静音才写 `N/A`。

```text
overall_soundscape: Steady rain taps against the café windows while low room ambience continues underneath. The entrance bell rings once, followed by wet footsteps and the soft scrape of a chair.
```

### 3. `non_diegetic_music`

英文 **1–3 句**，只写角色听不到、只有观众能听到的配乐。写配器、速度、节奏与动态变化；
**不要用抽象情绪词、不要解释配乐的情绪功能**。
画内可闻的歌唱/乐器/收音机/电视/手机音乐属于画内事件，写在第 1 段。没有就写 `N/A`。

```text
non_diegetic_music: Sparse piano notes at a slow tempo, joined by sustained low strings that gradually increase in volume before fading out.
```

## 四、各子模式怎么搭画面

| 子模式 | 首行 | 推荐结构 |
|--------|------|----------|
| T2VA | （无） | 直接用文字建完整时间线 |
| I2VA | 首帧对齐指令 | **首帧锚定 → 动作起势 → 连续发展 → 结果或反应**；先立住图里的风格/主体/构图/场景锚点，再写下一步动作；身份、服装、颜色、关键道具与空间关系保持一致 |
| FL2VA | 首尾帧对齐指令 | **首帧状态 → 可见的中间变化 → 差异逐步收窄 → 尾帧状态**；一般用单镜让模型从首帧连续插值到尾帧；只有注入事实明确要求才用多镜；末镜结束时必须落到尾帧 |
| L2VA | 尾帧对齐指令 | **合理的前置状态 → 明确的动作与过渡路径 → 末镜逐步收敛 → 落到尾帧**；参考图只锚定结尾，不要把它当成首镜 |

## 五、常见错误

| 错误 | 后果 |
|------|------|
| 写成中文三段（参考/叙事/约束）或写成 Ref2VA 六段 | 族不匹配，需重写 |
| 段名与正文分行写 | 与官方 base 形态不符（本族要求 `段名: 正文` 同行） |
| 该有对齐指令却缺首行 / T2VA 却写了对齐指令 | 违反本技能规则，需重写 |
| 自己改对齐指令里的时间戳 | 与系统按本镜时长校正的字面不符 |
| 用中文写主体 | 与官方 base 格式不符 |
| 台词未逐字、自创台词、翻译台词、漏写台词 | 与注入的【台词事实】不一致 |
| 台词在正文末尾集中堆砌、未绑定动作时间点 | 违反台词铁律 |
| 把对白/歌唱抄进 `overall_soundscape` | 官方要求这部分只留在主体段 |
| `non_diegetic_music` 用抽象情绪词 | 与官方写法不符 |
| 语言标签用缩写（zh/en/ja/ko/zh-CN）或缺标签 | 与官方 Language 全称要求不符 |
| delivery（语气/情绪）写进 `<d>` 里面 | 官方要求 delivery 在 `<d>` 外、动词后 |
| 把普通对白写成 off-screen voiceover / 加闭嘴描述 | 违反 `audio-system.md` §九判定表（默认开口），需重写 |
| 齐声拆成每人一个 `<d>`、或并排写 `(S1) (S2)` | 会被读成先后开口，需合并为 `(S1,S2)` 单 `<d>` |
| 切镜立刻对白（无 0.3–0.5 秒垫字） | 机械剪辑感、声音突兀，需补垫字重写 |
| 台词标点未按官方规范化 | 见 `rules-core.md` §一点五与 `h3-official-source.md` §四 |

完整三字段样例见 `examples-h3-base.md`（与 `examples.md`、`examples-h3.md` 互斥加载）。
