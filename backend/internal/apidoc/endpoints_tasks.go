package apidoc

var endpointDocsTasks = map[Kind]EndpointDoc{
	// ══ 异步任务（全模态统一读面） ══

	KindTasksList: {
		Kind: KindTasksList, Name: "任务列表",
		Summary: "列出本密钥的异步任务，图像 / 音乐 / 视频共用一套读面，按任务号游标分页。",
		Fields: []Field{
			queryParam(plat("limit", TypeInteger, ReqOptional, "20", "本页条数。")).withLim("max", 100, "1 ~ 100"),
			queryParam(plat("after", TypeString, ReqOptional, "—", "游标：只取比该任务**更旧**的任务。")).
				withNote("传上一页返回的 last_id。列表按任务号倒序，所以「更旧」= 更小的号。"),
			queryParam(plat("status", TypeString, ReqOptional, "—", "按状态筛选（与响应里的 status 同一套词）。")).
				withEnum("SUBMITTED", "IN_PROGRESS", "SUCCESS", "FAILURE"),
			queryParam(plat("modality", TypeString, ReqOptional, "—", "按模态筛选。")).
				withEnum("image", "music", "video"),
			queryParam(plat("model", TypeString, ReqOptional, "—", "按模型筛选。")),
		},
		Returns: append([]Field{
			ret("object", TypeString, "固定为 list。"),
			ret("data", TypeArray, "任务数组，元素与任务详情**同一个结构**。").withExample([]any{}),
			ret("has_more", TypeBoolean, "本页之后是否还有数据。翻页以它为准，不要用 total 判断。"),
			ret("total", TypeInteger, "符合条件的总条数。"),
			ret("first_id", TypeString, "本页第一条的任务号。").withNote("**空页时整个键不出现**（没有可指向的条目）。"),
			ret("last_id", TypeString, "本页最后一条的任务号；下一页把它传给 after。").withNote("空页时不出现，与 `first_id` 同进同退。"),
		}, TaskFlatFields()...),
		RunMode: RunJSON,
	},

	KindTasksGet: {
		Kind: KindTasksGet, Name: "任务详情",
		Summary: "查单个任务的状态与失败原因，建议 5~10 秒轮询一次；进入终态即停。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "任务号（`task_` 前缀）。")),
		},
		Returns: TaskFlatFields(),
		Response: ResponseSpec{
			Variants: []ResponseVariant{
				{
					Status: 200, Label: "排队 / 运行中",
					Returns: TaskFlatFields(),
					Example: TaskExampleFlatAccepted(),
					Notes:   []string{"`status` 是 SUBMITTED / IN_PROGRESS 时继续轮询；`progress` 给 `0%` 或 `50%`。"},
				},
				{
					Status: 200, Label: "已完成",
					Returns: TaskFlatFields(),
					Example: TaskExampleFlat("SUCCESS"),
					Notes:   []string{"产物用 `GET /v1/tasks/{id}/artifacts` 取清单，再按 `content_url` 下载。"},
				},
				{
					Status: 200, Label: "已失败",
					Returns: TaskFlatFields(),
					Example: TaskExampleFlat("FAILURE"),
					Notes:   []string{"`fail_reason` 是分类文案；费用已自动退回，产物清单为空。"},
				},
			},
		},
		Notes: []string{
			"**所有异步提交端点的任务都用这一个接口查询**（视频 / 再生成 / 图像异步 / 音乐 / 歌词）：提交拿到任务号后带它来查。",
			"任务归属按密钥校验：查别人的任务一律按「不存在」处理，不泄露是否存在。",
			"产物不在任务对象里：清单用 `GET /v1/tasks/{id}/artifacts`，字节用清单里的 `content_url`（免鉴权短时链接）。",
			"`FAILURE` 同时覆盖生成失败、超时全额返还与已取消，具体原因看 `fail_reason`。",
		},
		// GET + 任务号 + KEY：能试跑。异步闭环的第二步全靠它，禁掉等于让读者提交完无处可查。
		RunMode: RunJSON,
	},

	KindTasksArtifacts: {
		Kind: KindTasksArtifacts, Name: "任务产物清单",
		Summary: "列出任务已转存的产物；每项给出可直接打开的 `content_url`。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "任务号（`task_` 前缀）。")),
		},
		Returns: TaskArtifactFields(),
		Response: ResponseSpec{
			Variants: []ResponseVariant{
				{
					Status: 200, Label: "有产物",
					Returns: TaskArtifactFields(),
					Example: TaskExampleArtifactList(),
				},
				{
					Status: 200, Label: "还没有产物",
					Returns: TaskArtifactFields(),
					Example: Obj{
						{K: "task_id", V: "task_01J9HA7JPQ9A0Z6JZ3V8M9W6PZ"},
						{K: "artifacts", V: []any{}},
					},
					Notes: []string{"排队 / 运行中、失败、已过期都返回空数组（不是 null）。"},
				},
			},
		},
		Notes: []string{
			"序号是稠密编号：音乐出 2 首就是 `0` 和 `1`，中间不会跳号；失败与过期条目不占号。",
			"`content_url` 是**免鉴权**的短时链接，可直接给 `<img>` / `<video>` / 下载器；过期后重新调本接口。",
			"需要长期可用的地址时用带鉴权的 `GET /v1/tasks/{id}/artifacts/{key}/content`（支持 Range）。",
		},
		RunMode: RunJSON,
	},

	KindTasksArtifactContent: {
		Kind: KindTasksArtifactContent, Name: "下载任务产物",
		Summary: "按产物键下载字节（图片 / 音频 / 视频 / 歌词文本）。键就是清单里的 `key`。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "任务号（`task_` 前缀）。")),
			pathParam(plat("key", TypeString, ReqRequired, "0", "产物键（清单里的 `key`）；越界返回 404。")),
		},
		Returns: []Field{
			ret("（文件流）", TypeBinary, "按产物类型返回 image/*、audio/*、video/* 或 text/plain；过期返回 410。"),
		},
		Response: ResponseSpec{ContentType: "image/* / audio/* / video/* / text/plain"},
		Notes: []string{
			"支持 `Range`（206 + `Content-Range`），视频拖动与断点续传直接可用。",
			"产物过期或尚未转存时返回 410（不是 404）：410 明确表示「别再重试这条路」。",
		},
		// 产物是文件字节：按二进制渲染，能直接预览 / 下载。
		RunMode: RunBinary,
	},

	KindTasksCancel: {
		Kind: KindTasksCancel, Name: "取消任务",
		Summary: "取消**仍在排队、尚未开始生成**的任务（其余一律 409），费用自动退回。终态任务不会被物理删除（对账需要）。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "任务号（`task_` 前缀）。")),
		},
		Returns: TaskFlatFields(),
		Response: ResponseSpec{
			Variants: []ResponseVariant{{
				Status: 200, Label: "已取消",
				Returns: TaskFlatFields(),
				Example: TaskExampleFlat("FAILURE").With("fail_reason", "任务已取消"),
				Notes:   []string{"取消成功后 `status` 是 `FAILURE`（兼容词表没有单独的「已取消」），原因写在 `fail_reason`。"},
			}},
		},
		Notes: []string{
			"running / succeeded / failed / expired 都不可取消，返回 409 `task_not_cancelable`。",
		},
		// DELETE + 任务号 + KEY：能试跑。取消会退费，调试面板对 DELETE 做二次确认。
		RunMode: RunJSON,
	},

	KindVideoTaskGet: {
		Kind: KindVideoTaskGet, Name: "查询视频任务（兼容封套）",
		Summary: "与 `GET /v1/tasks/{id}` 同一份任务对象，外面包一层 `{code,message,data}` 并附主产物地址；给按第三方任务协议接入的应用使用。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "任务号（`task_` 前缀）。")),
		},
		Returns: []Field{
			ret("code", TypeString, "成功恒为 `success`；失败时是业务错误码。").withExample("success"),
			ret("message", TypeString, "失败文案；成功为空串。").withExample(""),
			ret("data", TypeObject, "任务对象，字段同 `GET /v1/tasks/{id}`，额外带 `result_url`。"),
		},
		Response: ResponseSpec{
			Variants: []ResponseVariant{{
				Status: 200, Label: "成功",
				Returns: append([]Field{
					ret("code", TypeString, "固定 success。").withExample("success"),
					ret("message", TypeString, "固定空串。").withExample(""),
					ret("data", TypeObject, "任务对象（含 result_url）。"),
				}, TaskFlatFields()...),
				Example: Obj{
					{K: "code", V: "success"},
					{K: "message", V: ""},
					{K: "data", V: TaskExampleFlat("SUCCESS").
						With("result_url", "https://api.example.com/v1/media/eyJ2Ijoy...")},
				},
			}},
		},
		Notes: []string{
			"失败时返回 `{code:,message:,data:null}` 形状（code 是业务码字符串、data 恒为 null），**不是** OpenAI 的 `{error:{…}}`。",
			"`result_url` 只是主产物（第 0 件）；完整清单用 `GET /v1/tasks/{id}/artifacts`。",
		},
		RunMode: RunJSON,
	},

	KindVideoGet: {
		Kind: KindVideoGet, Name: "查询视频对象",
		Summary: "OpenAI Video 形状：状态四态（queued / in_progress / completed / failed）、进度是整数。与 `GET /v1/tasks/{id}` 同一个任务，只是协议面不同。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "任务号（`task_` 前缀）。")),
		},
		Returns: []Field{
			ret("id", TypeString, "任务号（`task_` 前缀）。").withExample(flatExampleID),
			ret("task_id", TypeString, "同 `id`（兼容键，可能缺省）。"),
			ret("object", TypeString, "固定为 `video`。").withExample("video"),
			ret("model", TypeString, "模型 ID。").withExample("kling-v2"),
			ret("status", TypeString, "视频状态。").
				withEnum("queued", "in_progress", "completed", "failed").
				withNote("`failed` 同时覆盖生成失败、超时与取消 —— 视频对象没有这两个词。").
				withExample("in_progress"),
			ret("progress", TypeInteger, "进度 0 / 50 / 100（整数，不是带百分号的字符串）。").withExample(50),
			ret("created_at", TypeInteger, "创建时间（Unix 秒）。").withExample(int64(1762318830)),
			ret("completed_at", TypeInteger, "完成时间（Unix 秒，仅终态出现）。"),
			ret("error", TypeObject, "失败原因；成功时不出现。"),
			ret("error.message", TypeString, "分类文案。").withExample("任务处理失败，已全额返还"),
			ret("error.code", TypeString, "内部状态词（failed / expired / canceled）。").withExample("failed"),
		},
		Notes: []string{
			"与 `GET /v1/tasks/{id}` 返回**同一行数据**：状态词与进度类型不同是因为协议不同，不是两份数据。",
			"`expired` 与 `canceled` 在这里都显示成 `failed`，`error.code` 才区分原因。",
		},
		RunMode: RunJSON,
	},

	KindVideoContent: {
		Kind: KindVideoContent, Name: "下载视频",
		Summary: "取该视频任务的第 0 个产物（视频只有一个主产物）。支持 Range 续传；`HEAD` 只返回元信息。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "任务号（`task_` 前缀）。")),
		},
		Returns: []Field{
			ret("（文件流）", TypeBinary, "视频字节（通常 video/mp4）；任务未产出返回 409，产物过期返回 410。"),
		},
		Response: ResponseSpec{ContentType: "video/*"},
		Notes: []string{
			"成功时是字节流（真实 MIME + nosniff，支持 `Range` → 206 与 `HEAD`）；失败时是 JSON 错误体，**必须按 Content-Type 分流**。",
			"任务还没产出时返回 409 `artifact_not_ready`（继续轮询）；产物已过期返回 410 `file_gone`（别再试）；存储后端缺失返回 503。",
		},
		RunMode: RunBinary,
	},
}
