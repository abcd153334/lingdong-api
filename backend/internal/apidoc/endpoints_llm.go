package apidoc

var endpointDocsLLM = map[Kind]EndpointDoc{
	// ══ 语言模型 ══

	KindChatCompletions: {
		Kind: KindChatCompletions, Name: "对话补全",
		Summary: "多轮对话主接口，可带图片。兼容 OpenAI Chat 格式，所有厂商模型统一调用。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "用哪个模型，网关自动路由。").withMembers(),
			plat("messages", TypeArray, ReqRequired, "—", "对话记录数组。").
				withNote("每项 {role, content}；role 取 system 立规矩 / user 用户说 / assistant 模型答。"),
			std("messages[].role", TypeString, ReqRequired, "—", "这条是谁说的。").
				withEnum("system", "user", "assistant"),
			std("messages[].content", TypeAny, ReqRequired, "—", "该条消息的内容。").
				withNote(`文字用字符串；发图用数组 [{type:"text",text:"…"},{type:"image_url",image_url:{url:"…"}}]。`),
			std("stream", TypeBoolean, ReqOptional, "false", "打字机流式开关。").
				withNote("开启后返回 text/event-stream，以 data: [DONE] 结束。"),
			std("temperature", TypeNumber, ReqOptional, "1", "发散度：0 严谨，高值有创意。").
				withLim("min", 0, "0 ~ 2"),
			std("max_tokens", TypeInteger, ReqOptional, "模型上限", "回答长度上限。"),
			std("max_completion_tokens", TypeInteger, ReqOptional, "—", "回答长度上限（新版字段，与 max_tokens 二选一）。").
				withNote("两个都传时以 max_completion_tokens 为准。"),
			std("stream_options", TypeObject, ReqOptional, "—", "流式附加选项。").
				withNote(`常用 {include_usage:true}；OpenAI 系模型由平台自动开启，无需自己传。其它模型以实际返回为准。`),
			std("top_p", TypeNumber, ReqOptional, "1", "核采样，与 temperature 二选一。").
				withLim("min", 0, "0 ~ 1"),
			std("stop", TypeAny, ReqOptional, "—", "命中即停止输出，字符串或数组。").
				withNote("最多 4 个。"),
			std("tools", TypeArray, ReqOptional, "—", "函数调用：把函数定义交给模型。").
				withNote(`写法 [{type:"function", function:{name, description, parameters}}]。`),
			std("tool_choice", TypeAny, ReqOptional, "auto", "工具调用策略。").
				withNote(`auto 由模型决定 / none 禁止 / {type:"function",function:{name}} 强制指定。`),
			std("response_format", TypeObject, ReqOptional, "—", "强制输出 JSON。").
				withNote(`常用 {type:"json_object"}。`),
			vendor("seed", TypeInteger, ReqOptional, "随机", "固定随机种子便于复现。", "部分模型"),
		},
		Returns: []Field{
			ret("id", TypeString, "本次回答编号。"),
			ret("choices[].message.content", TypeString, "回答正文（非流式）。"),
			ret("choices[].delta.content", TypeString, "增量正文（流式，每个事件一段）。").noSketch(),
			ret("choices[].finish_reason", TypeString, "stop 正常 / length 截断 / tool_calls 调工具。"),
			ret("usage.prompt_tokens", TypeInteger, "输入词块。"),
			ret("usage.completion_tokens", TypeInteger, "输出词块。"),
			ret("usage.total_tokens", TypeInteger, "总词块。"),
		},
		Response: ResponseSpec{
			Variants: []ResponseVariant{
				{Status: 200, Label: "成功（JSON）", Notes: []string{
					"`stream: false`（默认）返回这个结构。",
				}},
				{
					Status: 200, Label: "流式（SSE）", ContentType: "text/event-stream",
					Raw: `data: {"id":"chatcmpl-abc","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"API"}}]}

data: {"id":"chatcmpl-abc","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"content":" 网关"}}]}

data: {"id":"chatcmpl-abc","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: {"id":"chatcmpl-abc","object":"chat.completion.chunk","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}

data: [DONE]`,
					Notes: []string{
						"`stream: true` 返回事件流，最后一行 `data: [DONE]` 结束。",
						"示例里的回答编号与词块数只是示意，实际值每次不同。",
					},
				},
			},
		},
		Example: Obj{
			{K: "model", V: "gpt-4o"},
			{K: "messages", V: []any{
				Obj{{K: "role", V: "system"}, {K: "content", V: "你是一个耐心的编程助手"}},
				Obj{{K: "role", V: "user"}, {K: "content", V: "用一句话解释什么是 API 网关"}},
			}},
			{K: "temperature", V: 0.7},
			{K: "stream", V: false},
		},
		Notes: []string{
			"流式每帧的 delta.content 顺序拼接即完整回答；网关已自动向厂商申请回传用量，末帧带 usage。",
		},
		Example2: Obj{
			{K: "model", V: "gpt-4o"},
			{K: "messages", V: []any{
				Obj{{K: "role", V: "user"}, {K: "content", V: "写一句关于春天的诗"}},
			}},
			{K: "stream", V: true},
		},
		ExampleTitle2: "流式输出（打字机效果）",
		RunMode:       RunSSE,
	},

	KindCompletions: {
		Kind: KindCompletions, Name: "文本补全",
		Summary: "单轮续写老接口，新项目建议用对话补全。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "用哪个模型。").withMembers(),
			plat("prompt", TypeString, ReqRequired, "—", "开头文字，模型接着写。"),
			std("max_tokens", TypeInteger, ReqOptional, "16", "续写上限。"),
			std("stream", TypeBoolean, ReqOptional, "false", "流式开关。").
				withNote("本平台**不生效**：该接口整段读完再返回。要流式请用对话补全。"),
			std("temperature", TypeNumber, ReqOptional, "1", "发散度。").withLim("min", 0, "0 ~ 2"),
		},
		Returns: []Field{
			ret("choices[].text", TypeString, "续写内容。"),
			ret("usage", TypeObject, "词块统计，同对话补全。"),
		},
		Example: Obj{
			{K: "model", V: "gpt-3.5-turbo-instruct"},
			{K: "prompt", V: "写一句关于春天的诗："},
			{K: "max_tokens", V: 50},
			{K: "temperature", V: 0.8},
		},
		RunMode: RunJSON,
	},

	KindResponses: {
		Kind: KindResponses, Name: "新版智能体接口",
		Summary: "OpenAI 新一代接口（模型 + 内置工具）。仅 OpenAI 协议模型可用。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "用哪个模型。").withMembers(),
			plat("input", TypeAny, ReqRequired, "—", "要发的内容。").
				withNote("字符串，或消息数组。"),
			std("tools", TypeArray, ReqOptional, "—", "内置工具列表。").
				withNote(`写法与对话补全不同，如 [{type:"web_search"}]。`),
			std("stream", TypeBoolean, ReqOptional, "false", "流式开关。").
				withNote("传 true 时按事件流返回（response.output_text.delta 等）；流结束不发 [DONE]，以 response.completed 收尾。"),
		},
		Returns: []Field{
			ret("output", TypeArray, "产出列表（文本、工具结果）。"),
			ret("usage", TypeObject, "词块统计。").
				withNote("流式下在 response.completed 事件的 response.usage 里。"),
		},
		Example: Obj{
			{K: "model", V: "gpt-4o"},
			{K: "input", V: "帮我查一下今天上海适合穿什么"},
		},
		RunMode: RunSSE,
	},

	KindResponsesCompact: {
		Kind: KindResponsesCompact, Name: "上下文压缩",
		Summary: "把一段长对话压成可继续使用的紧凑上下文（Codex 等智能体客户端用它控制上下文长度）。请求与响应形状与新版智能体接口一致。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "用哪个模型。").withMembers(),
			plat("input", TypeAny, ReqRequired, "—", "要压缩的内容。").
				withNote("字符串，或消息数组（与新版智能体接口相同）。"),
			std("instructions", TypeString, ReqOptional, "—", "压缩时遵守的额外说明。").
				withNote("原样下发；平台不认识该字段时按参数错误返回。"),
		},
		Returns: []Field{
			ret("id", TypeString, "本次压缩编号。"),
			ret("object", TypeString, "固定为 response.compaction。"),
			ret("output", TypeArray, "压缩后的内容块列表。"),
			ret("usage", TypeObject, "词块统计。").
				withNote("未返回用量时按估算计费并标记为未实测，金额可能略有偏差。"),
		},
		Example: Obj{
			{K: "model", V: "gpt-4o"},
			{K: "input", V: "（把上面的长对话压成一段摘要）"},
		},
		RunMode: RunJSON,
	},

	KindGeminiModels: {
		Kind: KindGeminiModels, Name: "模型列表（Gemini 格式）",
		Summary: "本密钥可用模型的清单，按 Gemini 的 `{models:[{name}]}` 形状返回。与 OpenAI 面的模型列表同一份数据、同一套过滤。",
		Fields: []Field{
			std("pageSize", TypeInteger, ReqOptional, "50", "每页条数。").
				withNote("1 ~ 1000；超出范围返回 400。"),
			std("pageToken", TypeString, ReqOptional, "—", "翻页游标。").
				withNote("取上一页响应里的 nextPageToken（十进制偏移）；非法值返回 400。"),
		},
		Returns: []Field{
			ret("models[].name", TypeString, "模型名，形如 `models/<id>`。").
				withNote("原样填回 `:generateContent` 前的路径段；去掉 `models/` 前缀也可。").
				withNote("不要自己拼 URL：前缀由服务端决定，不是对外契约。"),
			ret("models[].displayName", TypeString, "展示名。"),
			ret("models[].supportedGenerationMethods", TypeArray, "该模型支持的动作。").
				withNote("对话模型是 generateContent / streamGenerateContent；向量化模型是 embedContent。词块计数（countTokens）本平台不提供，因此不会出现在这里。"),
			ret("nextPageToken", TypeString, "下一页游标。**没有更多时整个键不出现**。"),
		},
		RunMode: RunJSON,
	},

	KindGeminiGenerate: {
		Kind: KindGeminiGenerate, Name: "内容生成（Gemini 格式）",
		Summary: "按 Gemini 协议做一次对话生成：请求 `{contents:[{parts:[{text}]}]}`，响应 `{candidates:[{content:{parts}}]}`。与对话补全同一能力、同一套计费。",
		Fields: []Field{
			pathParam(plat("model", TypeString, ReqRequired, "—", "模型名（路径里 `:generateContent` 之前的部分）。")),
			plat("contents", TypeArray, ReqRequired, "—", "对话内容，按时间顺序。").
				withNote("每项含 role（user / model）与 parts（文本、图片、工具调用）。"),
			plat("contents[].parts[].text", TypeString, ReqOptional, "—", "文本段。"),
			plat("contents[].parts[].inlineData", TypeObject, ReqOptional, "—", "内联图片（mimeType + base64 data）。").
				withNote("只支持图片（mimeType 以 image/ 开头）；音频/文档返回 400。"),
			plat("contents[].parts[].fileData", TypeObject, ReqOptional, "—", "图片直链（mimeType + fileUri）。"),
			std("systemInstruction", TypeObject, ReqOptional, "—", "系统提示（parts 里的文本）。"),
			std("generationConfig.temperature", TypeNumber, ReqOptional, "—", "发散度。"),
			std("generationConfig.topP", TypeNumber, ReqOptional, "—", "核采样阈值。"),
			std("generationConfig.topK", TypeInteger, ReqOptional, "—", "采样候选数。").
				withNote("本平台不生效：传了既不改变结果也不报错。"),
			std("generationConfig.maxOutputTokens", TypeInteger, ReqOptional, "—", "最大输出词块。").
				withNote("不传时按模型配置的输出上限冻结；传 0 视为不传。"),
			std("generationConfig.stopSequences", TypeArray, ReqOptional, "—", "停止序列，最多 4 条。"),
			std("generationConfig.responseMimeType", TypeString, ReqOptional, "—", "响应类型。").
				withNote("只支持 application/json（会转成 JSON 输出模式）；其它值返回 400。"),
			std("generationConfig.responseSchema", TypeObject, ReqOptional, "—", "结构化输出的 JSON Schema。").withNote("原样下发；平台不支持该结构时按参数错误返回。"),
			std("generationConfig.thinkingConfig.thinkingBudget", TypeInteger, ReqOptional, "—", "思考预算（词块）。").
				withNote("会被离散成 minimal / low / medium / high 四档下发，精度会丢失。"),
			std("generationConfig.responseModalities", TypeArray, ReqOptional, "—", "输出模态。").
				withNote("只接受纯文本输出，写别的值返回 400；图片生成请用 /v1/images/generations。"),
			std("tools", TypeArray, ReqOptional, "—", "自定义工具（functionDeclarations）。").
				withNote("服务端工具（googleSearch / codeExecution / urlContext）返回 400。"),
			std("toolConfig", TypeObject, ReqOptional, "—", "工具调用策略（AUTO / ANY / NONE）。"),
			std("cachedContent", TypeString, ReqOptional, "—", "上下文缓存引用。").
				withNote("返回 400：平台不支持上下文缓存引用，静默忽略会按全价收费。"),
			std("safetySettings", TypeArray, ReqOptional, "—", "安全设置。").
				withNote("本平台不生效：按平台策略执行，传了不报错。"),
		},
		Returns: []Field{
			ret("candidates[].content.parts[].text", TypeString, "正文或思考片段。"),
			ret("candidates[].content.parts[].thought", TypeBoolean, "该段是否思考内容。").withNote("只有模型给出推理内容时才会出现。"),
			ret("candidates[].content.parts[].functionCall", TypeObject, "工具调用（name + args 对象）。"),
			ret("candidates[].finishReason", TypeString, "STOP 正常结束 / MAX_TOKENS 截断 / SAFETY 被安全策略拦下 / OTHER 其它。"),
			ret("usageMetadata.promptTokenCount", TypeInteger, "输入词块。"),
			ret("usageMetadata.candidatesTokenCount", TypeInteger, "可见输出词块（不含思考）。"),
			ret("usageMetadata.thoughtsTokenCount", TypeInteger, "思考词块。"),
			ret("usageMetadata.cachedContentTokenCount", TypeInteger, "命中缓存的输入词块。"),
			ret("usageMetadata.totalTokenCount", TypeInteger, "总词块。"),
			ret("promptFeedback.blockReason", TypeString, "整条请求被拦下时为 SAFETY，此时没有 candidates。"),
			ret("modelVersion", TypeString, "实际使用的模型，形如 `models/<id>`。"),
		},
		Example: Obj{
			{K: "model", V: "gemini-2.0-flash"},
			{K: "contents", V: []any{map[string]any{
				"role":  "user",
				"parts": []any{map[string]any{"text": "用一句话介绍杭州"}},
			}}},
		},
		RunMode: RunSSE,
	},

	KindGeminiEmbedContent: {
		Kind: KindGeminiEmbedContent, Name: "向量化（Gemini 格式）",
		Summary: "按 Gemini 协议把文本转成向量：请求 `{content:{parts:[{text}]}}`，响应 `{embedding:{values:[…]}}`。与 /v1/embeddings 同一能力、同一套计费。",
		Fields: []Field{
			pathParam(plat("model", TypeString, ReqRequired, "—", "模型名。")),
			plat("content", TypeObject, ReqRequired, "—", "要编码的内容。").
				withNote("只支持文本 parts；图片/文件向量化返回 400。"),
			std("content.parts[].text", TypeString, ReqRequired, "—", "文本段。"),
			std("outputDimensionality", TypeInteger, ReqOptional, "—", "期望向量维度。").
				withNote("转成向量维度参数；不支持该参数时按参数错误返回。"),
			std("taskType", TypeString, ReqOptional, "—", "检索任务提示。").
				withNote("本平台不生效：没有对应参数，传了不报错。"),
		},
		Returns: []Field{
			ret("embedding.values", TypeArray, "向量（单条输入）。"),
			ret("embeddings[].values", TypeArray, "向量（多条输入时按输入顺序返回）。"),
			ret("usageMetadata.tokenCount", TypeInteger, "计入的输入词块。"),
		},
		Example: Obj{
			{K: "model", V: "text-embedding-004"},
			{K: "content", V: map[string]any{"parts": []any{map[string]any{"text": "杭州"}}}},
		},
		RunMode: RunJSON,
	},

	KindMessages: {
		Kind: KindMessages, Name: "对话补全（Anthropic 格式）",
		Summary: "与对话补全同一个能力，请求与响应按 Anthropic Messages 协议收发：Claude 系列客户端与 SDK 可以直接接入。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "用哪个模型。").withMembers(),
			plat("max_tokens", TypeInteger, ReqRequired, "—", "本次回答的最大输出词块。").
				withNote("该协议要求必填：不传或传 0 会返回 400。"),
			plat("messages", TypeArray, ReqRequired, "—", "对话内容，按时间顺序。").
				withNote("每项含 role（user / assistant）与 content（字符串，或文本 / 图片 / 工具块数组）。"),
			std("system", TypeAny, ReqOptional, "—", "系统提示。").
				withNote("字符串或文本块数组；多个文本块会拼成一段系统消息。"),
			std("tools", TypeArray, ReqOptional, "—", "可调用的工具定义。").
				withNote("每项形如 {name, description, input_schema}；只支持自定义工具（type 省略或 function）。"),
			std("tool_choice", TypeAny, ReqOptional, "auto", "工具选择策略。").
				withEnum("auto", "any", "tool", "none"),
			std("temperature", TypeNumber, ReqOptional, "1", "发散度，越大越随机。").withLim("min", 0, "0 ~ 1"),
			std("top_p", TypeNumber, ReqOptional, "1", "核采样阈值。").withLim("min", 0, "0 ~ 1"),
			std("top_k", TypeInteger, ReqOptional, "—", "采样候选数。").
				withNote("本平台不生效：传了既不改变结果也不报错。"),
			std("stop_sequences", TypeArray, ReqOptional, "—", "遇到这些文本就停止生成。").
				withNote("最多 4 条，超出部分会被忽略。"),
			std("stream", TypeBoolean, ReqOptional, "false", "流式开关。").
				withNote("传 true 时按事件流返回，每帧带事件名（message_start / content_block_delta / message_stop）。"),
			std("metadata", TypeObject, ReqOptional, "—", "调用方自带的标记。").
				withNote("user_id 会记录为调用者标记，便于按用户对账。"),
		},
		Returns: []Field{
			ret("id", TypeString, "本次回答编号，报障时提供它可定位到具体一次调用。"),
			ret("type", TypeString, "固定为 message。"),
			ret("role", TypeString, "固定为 assistant。"),
			ret("model", TypeString, "本次实际使用的模型。"),
			ret("content[].type", TypeString, "内容块类型：text 正文 / tool_use 工具调用。"),
			ret("content[].text", TypeString, "正文（type=text）。").noSketch(),
			ret("content[].id", TypeString, "工具调用编号（type=tool_use）。").noSketch(),
			ret("content[].name", TypeString, "工具名（type=tool_use）。").noSketch(),
			ret("content[].input", TypeObject, "工具入参（type=tool_use）。").noSketch(),
			ret("stop_reason", TypeString, "end_turn 正常结束 / max_tokens 截断 / tool_use 需要调工具。").
				withNote("流式下这个值在 message_delta 帧给出。"),
			ret("usage.input_tokens", TypeInteger, "输入词块，不含命中缓存的部分。"),
			ret("usage.output_tokens", TypeInteger, "输出词块。"),
			ret("usage.cache_read_input_tokens", TypeInteger, "命中缓存的输入词块。"),
			ret("usage.cache_creation_input_tokens", TypeInteger, "写入缓存的输入词块。"),
		},
		Response: ResponseSpec{
			Variants: []ResponseVariant{
				{Status: 200, Label: "成功（JSON）"},
				{
					Status: 200, Label: "流式（SSE）", ContentType: "text/event-stream",
					Raw: `event: message_start
data: {"type":"message_start","message":{"id":"msg_abc","type":"message","role":"assistant","model":"claude-3-5-sonnet","content":[],"usage":{"input_tokens":0,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"API 网关"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":12,"output_tokens":8}}

event: message_stop
data: {"type":"message_stop"}`,
					Notes: []string{
						"流式每帧都带事件名；正文在 content_block_delta 里逐段给出，顺序拼接即完整回答。",
						"用量以 message_delta 那一帧为准（首帧的 input_tokens 为 0 是正常的，那时还没有统计）。",
					},
				},
			},
		},
		Example: Obj{
			{K: "model", V: "claude-3-5-sonnet"},
			{K: "max_tokens", V: 1024},
			{K: "system", V: "你是一个耐心的编程助手"},
			{K: "messages", V: []any{
				Obj{{K: "role", V: "user"}, {K: "content", V: "用一句话解释什么是 API 网关"}},
			}},
		},
		Example2: Obj{
			{K: "model", V: "claude-3-5-sonnet"},
			{K: "max_tokens", V: 1024},
			{K: "stream", V: true},
			{K: "messages", V: []any{
				Obj{{K: "role", V: "user"}, {K: "content", V: "写一句关于春天的诗"}},
			}},
		},
		ExampleTitle2: "流式输出（打字机效果）",
		Notes: []string{
			"这是同一个能力的另一种请求格式：可用模型与对话补全完全一致。",
			"`max_tokens` 必填；`top_k` 不生效；`thinking`、`document`、`cache_control` 暂不支持，带这些内容会返回 400 而不是被悄悄忽略。",
			"词块计数接口（`/v1/messages/count_tokens`）暂不提供，会返回 501：请按本地估算管理上下文长度。",
			"鉴权用 `x-api-key` 或 `Authorization: Bearer`，`anthropic-version` 头会被忽略（任意值都按本页契约处理）。",
		},
		RunMode: RunSSE,
	},

	// ══ 向量与检索 ══

	KindEmbeddings: {
		Kind: KindEmbeddings, Name: "文本向量化",
		Summary: "文字变向量，语义越近向量越近。搜索 / 推荐 / RAG 的地基。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "向量化模型。").withMembers(),
			plat("input", TypeAny, ReqRequired, "—", "要向量化的文字。").
				withNote("字符串，或字符串数组（批量处理）。"),
			std("dimensions", TypeInteger, ReqOptional, "模型默认", "压缩向量长度，省存储。").
				withNote("仅部分模型支持，如 256 / 1024。"),
			std("encoding_format", TypeString, ReqOptional, "float", "返回编码。").
				withEnum("float", "base64"),
		},
		Returns: []Field{
			ret("data[].embedding", TypeArray, "向量本体，存进向量库即可检索。"),
			ret("usage.prompt_tokens", TypeInteger, "消耗词块。"),
		},
		Example: Obj{
			{K: "model", V: "text-embedding-3-small"},
			{K: "input", V: "灵动 API 提供统一的模型调用接口"},
		},
		RunMode: RunJSON,
	},

	KindRerank: {
		Kind: KindRerank, Name: "相关性重排",
		Summary: "按问题与候选文档的相关度重新排序，RAG 精排用。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "重排模型。").withMembers(),
			plat("query", TypeString, ReqRequired, "—", "问题或检索词。"),
			plat("documents", TypeArray, ReqRequired, "—", "候选文档列表（字符串数组）。"),
			std("top_n", TypeInteger, ReqOptional, "全部", "只要前 N 条。"),
		},
		Returns: []Field{
			ret("results[].index", TypeInteger, "对应文档下标。"),
			ret("results[].relevance_score", TypeNumber, "相关度 0~1，已按降序返回。"),
		},
		Example: Obj{
			{K: "model", V: "rerank-v2"},
			{K: "query", V: "如何退款"},
			{K: "documents", V: []any{"退款政策说明…", "发票开具流程…"}},
			{K: "top_n", V: 2},
		},
		RunMode: RunJSON,
	},
}
