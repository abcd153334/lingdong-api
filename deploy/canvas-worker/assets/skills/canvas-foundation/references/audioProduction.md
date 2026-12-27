# 音频生成的画布映射

音频生成节点同时承担**语音合成（tts）**与**音乐生成（music）**。本文件只说明操作流程与参数语义；模型有哪些音色、格式、语速范围、情绪/音乐开关与 `other` 字段，一律以 `node:getConfig` 返回的 `selectedModel` 与 `models` 为准，函数参数以 `getNodeTools` 为准，不凭经验猜模型字段。

## 0. 先读现状

1. 用 `getCanvas` 找到音频生成节点，或从 `availableNodeTypes` 确认可用的音频生成节点类型。
2. 用 `getNodeTools` 确认该节点实际提供的函数（常见为 `getConfig` / `searchVoices` / `setConfig` / `setPrompt` / `generateAudio` / `getGenerationStatus` / `cancelGeneration`）；没有的函数不要假设存在。
3. 调用 `getConfig` 读取 `kind`、`selectedModel`、`models`、`inputLimits` 与当前 `other`。节点只有两种能力：
   - `kind: "tts"`：语音合成，输出朗读音频；
   - `kind: "music"`：音乐生成，输出歌曲或纯音乐。
4. 节点输入端口 `in` 接受图片、音频和文本：文本数量不限，图片与音频互斥且合计最多 1 个；文本引用会拼入节点提示词，音频连线在 TTS 中可作为参考音频。输出端口为 `audio`。

## 1. 语音合成（tts）

### 1.1 选模型与基础参数

- 用 `setConfig` 指定 `kind: "tts"` 与 `providerId` + `modelId`（必须同时提供），或只给 `kind` 让节点按默认模型重选；`kind` 与模型能力不一致会被拒绝。
- 先看 `getConfig` 的 `selectedModel` 与 `models`；`models` 中按 `providerId` / `modelId` 找到当前模型的完整条目（大音色列表同样按 `voiceCount`/`voiceGroups` 摘要，完整音色用 `searchVoices` 查询），以下能力以该条目为准：
  - `formats`：可用的输出格式，`setConfig.format` 只能从中选；
  - `speedRange`：语速范围，`setConfig.speed` 不能越界；
  - `rules`：情绪/扩展参数，写入 `setConfig.other`，只传模型规则中存在的字段。
- 切换模型或 `kind` 后重新读一次 `getConfig` 核对，节点会清理异能力参数并补默认值。

### 1.2 音色参考：先判断模型需要哪一种

语音合成必须确定“用什么声音”，按以下顺序判断，**只使用一种来源，不要同时设置冲突来源**：

1. **模型自带音色（契约音色）**：以 `selectedModel.voiceCount > 0` 判断模型有契约音色（不要用 `voices` 是否存在判断：音色超过 24 个时 `getConfig` 只给 `voiceCount` 与 `voiceGroups`，不内联完整 `voices`）。
   - 当前音色详情在 `selectedModel.voice`（含 `voice` 值、中文名 `title`、性别/年龄/特质/场景/语种等元数据）；实际传给请求的是 `config.voice` 或 `setConfig.voice` 的音色值。
   - 选择音色：`voiceCount ≤ 24` 且 `selectedModel.voices` 已内联时，直接按元数据挑选；音色更多时先调用 `searchVoices` 检索（`query` 匹配名称/描述/特质/场景/语种/分组，或用 `category`/`gender`/`language`/`scene`/`source`/`voice` 精确过滤，`limit` 默认 10、最大 30），再把返回项的 `voice` 传给 `setConfig.voice`。
   - 按用户需求选音色：结合名称、描述、`traits`（声线特质）、`scenes`（适用场景）、`languages`（语种/方言）、`gender`/`age` 与 `features`（SSML/指令控制/时间戳）判断；**不得编造音色值**，只能使用 `getConfig` 或 `searchVoices` 返回的 `voice`。
   - 模型有契约音色时不需要参考音频，也不要再给节点连接参考音频或设置 `voiceLibraryId`。
2. **本机音色库（仅桌面端）**：模型没有契约音色、且当前是桌面端时，可用 `setConfig.voiceLibraryId` 指定本机音色库条目。ID 必须来自用户提供或节点已有配置，不得编造；Web 端不支持本机音色库，传 `voiceLibraryId` 会被拒绝。
3. **参考音频（上传或连线）**：模型没有契约音色，且属于以下任一情况时必须提供参考音频：
   - 桌面端本地音色克隆模型（例如 IndexTTS 这类非云端 TTS）；
   - 模型 `rules` 中声明了 `reference_audio`（双端均按此判断，模型没有声明时不要硬塞参考音频）。
   - 提供方式：
     - 用户在节点 UI 上传参考音频；
     - 助手把已有 AUDIO 输出连入音频生成节点的 `in` 端口。需要新建音频源时：先创建音频节点，用音频节点的 `setAudio({ path, mimeType })` 选择工作区内已有的音频文件（path 为工作区相对路径），再把它 `audio` 输出连到音频生成节点 `in`；也可以直接连接已有音乐/TTS/音频节点的输出。
   - 参考音频是工作区里的真实音频文件，不能把图片、文本或提示词当作参考音频；图片与音频不能同时连入。
   - 如果既没有模型音色、没有可用的本机音色库，也没有可连接的参考音频，先向用户索要或请用户上传，不要发起生成。
4. **不需要参考音频的情况**：云端 TTS 模型没有契约音色且 `rules` 未声明 `reference_audio` 时，使用模型默认声音即可直接生成；不要额外连接参考音频。

优先级说明：模型有契约音色时只用 `voice`；没有契约音色时，桌面端本机音色库优先于上传/连线参考音频；不要在同一节点同时保留多个来源。

### 1.3 文本与参数

- 用 `setPrompt({ prompt })` 写入**待朗读文本**；提示词不是参考音频的载体，不要把参考音频路径写进提示词或 `other.reference_audio`。
- 参考音频通过连线、节点 UI 上传或本机音色库提供；文本引用会拼入朗读文本，接线后核对实际文本。
- 生成前调用 `getConfig` 并读取入边，核对：模型、朗读文本、格式、音色来源（模型音色/本机音色库/参考音频）、语速、`other` 扩展参数。

## 2. 音乐生成（music）

### 2.1 选模型与提示词唯一文本源

- 用 `setConfig` 指定 `kind: "music"` 与音乐模型；音乐模型不接受 `format`、`voice`、`voiceLibraryId`、`speed`，这些参数会被拒绝。
- 画布音乐节点只有**节点提示词**一个文本源，`setPrompt` 的内容随模式变化：
  - **纯音乐**（模型声明纯音乐开关且开启）：提示词是纯音乐风格/氛围描述；
  - **自定义歌词**（模型声明自定义歌词开关且开启，且未开启纯音乐）：提示词是歌词；
  - **普通模式**（两者都未开启）：提示词是音乐风格、主题或灵感描述。
- 不要把 `lyrics`、`tags`、`style` 写入 `other`；歌词写在节点提示词里。

### 2.2 音乐开关与扩展参数

- 先看 `getConfig` 的 `selectedModel.music` 与 `models` 的 `rules`，再通过 `setConfig.other` 设置音乐开关/字段。常见语义字段为：
  - 纯音乐：`instrumental` 或 `make_instrumental`（以模型规则实际字段为准）；
  - 自定义歌词：`custom_mode`；
  - 歌名：`title`（模型规则声明时可用）。
- 纯音乐与自定义歌词互斥：开启纯音乐时关闭自定义歌词并清空歌词；关闭自定义歌词时不再保留歌词参数。`setConfig` 只更新传入的字段，其余保留。
- 音乐生成不需要音色参考音频，也不使用 `voice`/`voiceLibraryId`；不要给音乐节点连接参考音频或图片来“补音色”。
- 生成前核对模型、提示词用途（歌词/纯音乐风格/普通描述）、`other` 开关与歌名，并向用户确认费用与数量。

## 3. 提交与交付

- 需要消耗算力时，先向用户展示本次生成的模型、文本/歌词、模式、音色来源或音乐开关、数量与费用，得到明确同意后再调用 `generateAudio`。
- `generateAudio` 返回“已开始”不等于完成；提交后结束本轮，不轮询。用户下一轮开口或需要核对时，再用 `getGenerationStatus` 读取结果。
- 失败时先读错误并检查当前配置；不要擅自换模型、删参考音频、改音乐模式或降规格来“跑通”，这些变更先说明影响并询问用户。
