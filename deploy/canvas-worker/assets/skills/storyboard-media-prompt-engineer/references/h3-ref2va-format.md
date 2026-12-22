# MiniMax H3 全参考模式（Ref2VA）六段写法

对标依据：官方指令提炼存档 `references/h3-official-source.md`（不进 runtime，仅维护时对标核对；与系统机器注入冲突处一律以系统注入为准）。

**规则的唯一权威在代码**：`packages/shared/src/video/video-prompt-format.ts`。
段名清单的单一数据源是该文件的段名常量数组（六段 `H3_SECTION_TITLES`），
本文件只说明「每段该写什么」。

> 判族（母本见 `rules-core.md` §三判族规范文本）：注入块有 `格式族：h3_ref2va` 标记行时适用本文件；
> 标记行缺失时按块内「目标格式族：MiniMax H3 …」描述行兜底；仍无法判族 → 按中文三段族写并禁用 H3 段名与标记。
> `格式族：h3_base` 时读 `h3-base-format.md`；没有块时读 `video-template.md`。

## 一、什么时候用它

系统注入了【视频提示词格式（本镜必须遵守）】块，且块内 `格式族：h3_ref2va` 时用它。
（= 目标模型为 MiniMax H3，且本镜管线为宫格或库多参考，或单图管线带参考音色；AutoDL / Grsai 通道的单图管线无参考音色也走本族，因为请求按参考图语义提交。）

没有该块 → 按 `video-template.md` 写中文三段（参考 → 叙事 → 约束）。

## 二、六段顺序（不可增删、不可改名、不可换序）

| # | 段名 | 写什么 |
|---|------|--------|
| 1 | `subject_definitions` | 每个参考素材的定义行。**由系统注入的参考绑定行负责，原样保留、不要改写编号、不要新增编号。** |
| 2 | `summary` | 一段英文，以方括号任务类型前缀开头，例如 `[reference generation + audio reference]`。只使用已在第 1 段定义过的编号。 |
| 3 | `retention_analysis` | 每个编号一行，写清「保留 / 转移 / 引用」关系。参考音色必须是 `<Audio N>: reference - …without copying the original signal`。**不写说话人编号 `(Sx)`。** |
| 4 | `detailed_description` | 主体。先用一两句英文交代整体风格，再按 `[Shot 1]`、`[Shot 2] At MM:SS.mmm` 顺序写画面、动作、运镜、声音、说话人与台词。 |
| 5 | `overall_soundscape` | 全片环境声与物理声，英文 1–4 句、一段连续文字。 |
| 6 | `non_diegetic_music` | 只有观众能听见的配乐，英文 1–3 句；没有就写 `N/A`。 |

段名独占一行、以英文冒号结尾；段与段之间空一行。**正文一律用英文**，只有台词、歌词与画面可见文字保留原文。

## 三、引用标记

只用 `<Subject N>` / `<Picture N>` / `<Video N>` / `<Audio N>`，编号恒等于系统【参考图清单】【参考音频清单】的槽位号：

| 标记 | 什么时候单列一行 |
|------|------------------|
| `<Subject N>` | 会在成片里**实际使用**的可见内容：人物/动物/物体、场景/环境、服装/道具/界面/特效、风格/动作/表情/姿态 |
| `<Picture N>` | 该参考图**本身就是**某个镜头的首帧/关键帧/尾帧/构图锚点，或作故事板/分镜规划参考 |
| `<Video N>` | 整片级关系：剪辑原片、从原片结尾续写、参考原片的运镜/剪辑/节奏/时间结构 |
| `<Audio N>` | 独立音频，或参考视频里被启用的同步音轨（复制 / 音色参考 / 音乐风格参考 / 节拍参考） |

- **本产品收窄**：机器只对首帧/尾帧槽位产出 `<Picture N>`；宫格整图与单张分镜在 `subject_definitions` 中是 `<Subject N>`（storyboard grid / storyboard）。标记与编号一律以系统注入行为准，不要自创 `<Picture N>`。
- **关键区别（常见错误）**：如果一张图只是用来定义角色、场景、服装或风格，**不要**为它单列 `<Picture N>`；
  把它并进对应的 `<Subject N>` 定义里引用其来源即可（例：`<Subject 1> is the young woman in <Picture 1>, with …`）。
  `<Picture N>` 只给「画面锚点 / 分镜规划」用。
- `<Video N>` 只标识素材或结构来源，**不能替代** `<Subject N>`：从参考视频里复用的人、物、场景、动作仍归 `<Subject N>`。
- `<Video N>` 与 `<Audio N>` **各自独立编号**，同一份参考视频可能同时是 `<Video 1>` 与 `<Audio 2>`，编号不同不代表来源不同。
  普通参考视频不因为文件里有声音就产生 `<Audio N>`。
- 一个素材只在首次出现处定义一次，后续沿用同一编号，不重新定义。
- **正文里禁止出现 `@图片N` / `@音频N`**，那是中文三段族的标记。

## 四、保留关系标记（第 3 段）

画面类（`<Subject>` / `<Picture>` / `<Video>`）：`fully_preserved`、`partially_preserved`、`attribute_transfer`、`weak_reference`。

音频类（`<Audio>`）：`fully_copy`、`partially_copy`、`reference`、`weak_reference`。

- 行格式：`<Subject 1> (appears in [Shot 1], [Shot 3]): fully_preserved - …`；帧锚点写 `<Picture 2> ([Shot 1] first frame): fully_preserved - …`。
- 只在第 1 段已定义的引用角色范围内选标记；成片新增的动作、背景或剧情**不算**参考保真度损失。
- `fully_preserved` 必须点名被保留的特征（identity、costume、spatial layout 等），不要只写关系词。
- `appears in` 列出的 `[Shot N]` 必须与 `detailed_description` 实际写出的分镜一一对应；正文没写的镜头不得出现在 `appears in` 里。
- `<Picture N>` 写它担任的角色而不是 appears in：`<Picture 2> ([Shot 1] first frame): fully_preserved - …`。

> 本产品上传的音色槽**只允许 `reference`**：只借音色与语速，不复制原信号、不带入原对白。
> 写 `fully_copy` / `partially_copy` 会被拒绝——那是「参考音频被当成成片音轨播放」的写法。
> 音色行由系统兜底校正为规范 `reference` 行；按规范形态写，但不要臆造措辞变体（机器字面见 `audio-system.md` §八）。

## 五、summary 段细则（第 2 段）

- summary 只写成片目标：类型、核心事件、时长意向、成片要达成的效果。**不要复述素材清单**。
- 任务类型按素材实际角色选：`[reference generation]`、`[video editing]`、`[video continuation]`、`[audio reuse]`、
  `[audio reference]`、`[keyframe completion]`（多个用 `" + "` 连接）。`[keyframe completion]` 仅在本产品参考图作帧锚点/分镜规划时使用；不要因为附了音频就改成 audio reuse；
  仅当明确要求剪辑、转场、特效、画中画、变速、混音、配乐替换时才用 video editing / audio reuse。
- 禁止 `[text to video]`，禁止自造 first-frame-to-video 之类的前缀。
- 只使用已在第 1 段定义过的编号；**不得引入新的参考标签**。
- 注入块示例 `[reference generation + audio reference]` 即本产品带参考音色时的标准形态。

## 六、detailed_description 写法（第 4 段）

### 风格开场与镜头七件事

- 先用一两句英文交代整体风格（画质、色调、镜头语言），风格开场必须写在 `[Shot 1]` 之前；
  注入事实指定了风格词（水墨、赛博朋克、定格动画等）必须用它，不要改回默认 cinematic realistic。
- 每个镜头至少写清七件事：构图/景别、主体外观与在画面中的位置、环境与光线、动作与状态、
  运镜（类型 + 幅度 + 速度）、当前声音、参考内容具体在哪里生效。
- 重要 `<Subject N>` 第一次清楚出场时，把定义段锁定的外观落到这个镜头的可见画面里（位置 + 当前动作）；
  之后沿用同一标签，不要重新定义标签含义。

### 素材图类型路由（只影响本段的调用方式）

先判断参考图是「场景拼图」还是「角色设集」，两类互斥：

- **场景拼图 / 宫格整图**：按格位方位展开（Upper-left / Upper-right / Lower-left / Lower-right 或注入的格位图例），
  每格写清空间、陈设、光线与标志物，并按格序映射到对应 `[Shot N]` 或运镜落点；
  不要把整张拼图当成一个平面，也不要融成一句「一座寺庙」。
- **角色设集（三视图/表情/细节拼图）**：禁止按象限拆成多个场景或多人；正文调用视角时写
  `referencing the profile/back view of <Subject N>`（或 front view / three-quarter view / detail inset），
  从同一 `<Subject N>` 取侧面、背面或特写，不要新开标签、不要按格子另定义。

> 官方定义句粒度细则仅存档于 `h3-official-source.md` §五；本产品定义段由系统注入，不要改写。

### 镜数与时长

- 每镜需要 2.5–4.0 秒呼吸空间才能稳住物理与身份；禁止 1 秒碎切，禁止为每个参考单独切一镜。
- **系统注入的镜头分段骨架与时长分段事实优先**：镜序与切点按事实写，切点必须严格小于本镜时长。
- 事实未给分段时按官方表兜底（含 `[Shot 1]`，既是上限也是下限）：4.0–6.0 秒最多 1–2 镜；
  7.0–10.0 秒最多 2–3 镜；11.0–15.0 秒最多 3–5 镜。
- 事实已给出 N 个分镜时，先按镜数反推总时长再写切点，禁止死守 5 秒：
  1 镜 → 4.0–6.0 秒；2 镜 → 5.0–6.0 秒（对白密可到 7.0–10.0）；3 镜 → 7.0–10.0 秒（对白密可到 11.0–12.0）；
  4 镜 → 12.0–15.0 秒；5 镜 → 13.0–15.0 秒。
  分镜与对白完整性是硬约束，不得为迁就短时长删镜、并镜、跳号或吞掉后镜对白。
- 多主体/多参考在短片（尤其 4–6 秒）必须同框调度：用前景/中景/后景把角色、生物、载具、场景放进同一画面互动，
  禁止一人一镜、一参考一镜的孤立幻灯片；一条连贯运镜（Tracking Shot、Pan、Push In）可以在同一镜里带出全部参考。

### 镜头衔接

- **视觉垫字（Visual Buffer）**：镜头切过去后，先写 0.3–0.5 秒微动作缓冲（转头、停顿、对视、换气、落步、
  推门前的停顿），再触发台词；禁止 `[Shot N]` 一开场就 `<d>`。
- **视线引导与因果衔接（Eyeline & Action Match）**：上一镜的动作或视线落点直接作为下一镜的起幅焦点；
  `[Shot 1]` 的动作要能触发下一镜的反应。
- 镜间用 Match on Action、Eyeline Match 或 Whip Pan 衔接；只有景别或轻微角度变化时优先用运镜而不是剪辑。
  普通剪辑用 `the camera cuts to` / `the shot cuts to` / `the shot transitions to` 等；注入事实明确要求时才用叠化/淡入淡出/划像。
  运镜「类型 + 幅度 + 速度」的官方词表见 `h3-base-format.md`。

### 屏显文字

画面里真实可见的横幅、招牌、标签、字幕牌、霓虹文字，用**英文双引号**包住并保留原文，不翻译：

```text
A red neon sign reading "营业中" glows above the doorway.
```

### 篇幅与语速

生成类任务 `detailed_description` 通常 **350–500 英文词**；台词密集时以塞满完整台词时间线为优先，不硬凑词数；
单镜**不**因为只有一个镜头就自动变短，按信息量分配细节。自然语速约每秒 2.5 个英文词，不要把时长塞满对白；
台词密集时可按分镜反推拉长总时长，不得为凑时长删对白、删分镜。避免把它写成剧情梗概或参考关系清单。

## 七、台词、说话人与发声

### 台词

- 台词**只能**取自系统注入的【台词事实】表；表里每一句都必须**逐字**写进 `detailed_description`，写成 `<d>[Chinese] 台词原文</d>`（每句恰一次）。每镜尽量一句；台词事实给同一镜多句时合并进同一 `<d>`，不得删句或改写。
- **不得新增、删减、改写、翻译或自创台词**；【台词事实】标为「本镜无台词」时不得出现任何 `<d>` 台词。
- 每句台词必须**落在其对应动作发生的 `[Shot N] At MM:SS.mmm` 时间点内**，禁止在 `detailed_description` 末尾集中堆砌。
- 保留原文语言与原文用词；标点按官方规范化到 `, . ? !`，句末用 `.`/`?`/`!`；去掉重复波浪号、表情、装饰符号（只规范标点，不改词；见 `rules-core.md` §一点五）。
- 听不清的片段写 `[unclear]`，**不要猜写或改写**。
- 只参考音色/节奏/情绪时，**不要**把参考音频里的原对白带进成片。

### 说话人编号

- 给发声源稳定编号 `(S1)`、`(S2)`（含旁白、画外音），**按成片实际发声顺序一次性分配**；同一发声源全程复用同一编号；从不发声的角色不编号。
- 多人齐声/合唱：写复合编号 `(S1,S2)`；同一句只写一个 `<d>`，细则见 `audio-system.md` §九。
- 有画面引用的说话人：写 `<Subject N> (Sx)`（例：`<Subject 2> (S1) turns toward the woman and says, <d>[English] …</d>`）。
- 没有对应 `<Subject N>` 的说话人：写稳定的声音描述 + `(Sx)`。
- `subject_definitions` 的音色行由系统机器拼装并整段替换（角色名形态、无 `(Sx)`），**原样保留、不得改写**；
  也不得按官方句式 `<Audio 1> is the voice-timbre reference for <Subject 1> (S1).` 改写机器行（该句式仅存档于 `h3-official-source.md` §十六）。
- 只在被直接复用的 BGM/完整音轨里出现的唱词/口播，用 `<Audio N>` 作可听来源，**不要臆造** `(Sx)`。
- `retention_analysis` 里**不要**写 `(Sx)`。

### 画外音与开口判定

何时开口、何时画外音，按 `audio-system.md` §九判定表执行（唯一权威）：注入事实未明示时一律默认开口 `says`，
禁止把普通对白写成画外音或加闭嘴描述。只有事实明示旁白/解说/内心独白，或说话人确定不在画面内时，才按 §九对应行写：

```text
<Subject 1> (S1) says off-screen, <d>[Chinese] 师姐，我们就快要到了。</d>
<Subject 1> (S1) says in an off-screen voiceover, while their lips remain completely closed, <d>[Chinese] 故事就从这里开始。</d>
a male narrator (S4) says in an off-screen voiceover, <d>[Chinese] 欲知后事如何，且听下回分解。</d>
```

- `says off-screen`：说话人不在画面内（事实明示的画外应答、未出场角色发声）。
- `says in an off-screen voiceover, while their lips remain completely closed`：仅限事实明示内心独白/思维配音/闭口配音。
- `narrator (Sx) says in an off-screen voiceover`：事实明示旁白/解说，不带闭嘴描述。

### 台词跨剪辑 / 被截断

- 同一句台词/歌词跨剪辑：在**两端**连接点写 `<scenetrans>`，并明说音频跨剪连续（`continues seamlessly across the cut` / `carries over from the previous shot` 等）。
- 语音被片尾截断：用 `<cutoff>`。
- 注入事实里已有的 `<scenetrans>` / `<cutoff>` 原样保留在同一位置，不得删掉或改成散文。

## 八、两段声音（第 5 / 第 6 段）

- `overall_soundscape`：英文 **1–4 句**、一段连续文字，概述全片环境声、物理动作声与非语言人声（风、雨、车流、脚步、衣物摩擦、撞击、呼吸、笑声、喘息）。
  对白、歌唱、画内音乐已属第 4 段，**不要在这里重复**。只有用户明确要求全程静音才写 `N/A`。
  台词出来前的铺垫声（脚步、开门、风雪、布料）写进本段，不要只在对白当下才出现声音（J-Cut / L-Cut，见 §六 镜头衔接）。
- `non_diegetic_music`：英文 **1–3 句**，只写角色听不到、只有观众能听到的配乐；写配器、速度、节奏、动态变化，
  **不要用抽象情绪词、不要解释配乐的情绪功能**。画内可闻的歌唱/乐器/收音机/电视/手机音乐属于画内事件，写在第 4 段。没有就写 `N/A`。
- 参考音频的复制/引用关系，只在**对应的可听层**里说明：环境与音效写进 `overall_soundscape`，观众专属配乐写进 `non_diegetic_music`。

## 九、常见错误

| 错误 | 后果 |
|------|------|
| 改成中文三段 / 只写三段 | 模型收到非全参考格式，参考关系失效 |
| 用中文写 `detailed_description` | 与官方全参考格式不符 |
| 把纯素材图单列成 `<Picture N>` | 参考标签语义错位；应并入对应 `<Subject N>` |
| `<Audio N>` 写成 `fully_copy` | 参考音色被当成成片音轨播放（本文件存在的主因） |
| 漏写或自创台词、翻译台词 | 与注入的【台词事实】不一致，需按事实表重写 |
| 台词未绑定动作时间点、在段末集中堆砌 | 违反台词铁律，需重写 |
| 缺段、换序、改段名、段体为空 | 违反本技能规则，需重写 |
| 正文出现 `@图片N` / `@音频N` | 违反本技能规则，需重写 |
| 自己重编号、新增编号 | 与输入槽位错位，参考绑定失效 |
| `retention_analysis` 里写 `(Sx)` | 与官方格式不符 |
| `non_diegetic_music` 写抽象情绪词 | 与官方写法不符，模型得不到可执行的配乐指令 |
| 语言标签用缩写（zh/en/ja/ko/zh-CN）或缺标签 | 与官方 Language 全称要求不符 |
| delivery（语气/情绪）写进 `<d>` 里面 | 官方要求 delivery 在 `<d>` 外、动词后 |
| 把普通对白写成 off-screen voiceover / 加闭嘴描述 | 违反 `audio-system.md` §九判定表（默认开口），需重写 |
| 齐声拆成每人一个 `<d>`、或并排写 `(S1) (S2)` | 会被读成先后开口，需合并为 `(S1,S2)` 单 `<d>` |
| 切镜立刻对白（无 0.3–0.5 秒垫字） | 机械剪辑感、声音突兀，需补垫字重写 |
| `appears in` 列出正文未写的镜头 | 与 `detailed_description` 不对应，需改 |
| summary 自造任务前缀 / 复述素材清单 / 引入新标签 | 与官方 summary 规则不符 |
| 把角色设集按象限拆成多人/多场景 | 素材图类型路由错误，需重写 |
| 未经系统注入自行改写 `<Audio N>` 音色行 | 与机器参考段错位，需还原 |

完整六段样例见 `examples-h3.md`（与 `examples.md`、`examples-h3-base.md` 互斥加载）。
