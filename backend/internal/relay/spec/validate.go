package spec

import (
	"fmt"
	"lingdong-api/internal/apidoc"
	"sort"
	"strings"
)

// Validate 校验规格（保存期强校验；所有失败都带字段名，便于管理台定位）。
func (s *Spec) Validate() error {
	if !slugRe.MatchString(s.Slug) {
		return fieldErr("slug", "规格标识需为小写字母开头、2–32 位（小写字母/数字/连字符）")
	}
	if strings.TrimSpace(s.Label) == "" {
		return fieldErr("label", "请填写规格名称")
	}
	if len([]rune(s.Label)) > MaxLabelRunes {
		return fieldErr("label", fmt.Sprintf("规格名称不超过 %d 个字", MaxLabelRunes))
	}
	if len(s.Endpoints) == 0 {
		return fieldErr("endpoints", "至少声明一个端点")
	}
	if len(s.Endpoints) > MaxEndpoints {
		return fieldErr("endpoints", fmt.Sprintf("端点最多 %d 个", MaxEndpoints))
	}

	keys := make([]string, 0, len(s.Endpoints))
	for k := range s.Endpoints {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// 两轮而不是一轮：轮询端点的合法性依赖「提交端点声明了什么 async」，
	// 一轮遍历里先遇到 @poll 就看不到提交端点的规则（字典序碰巧成立不算设计）。
	submits := make([]string, 0, len(keys))
	polls := make([]string, 0, 2)
	for _, key := range keys {
		if IsPollKey(key) {
			polls = append(polls, key)
		} else {
			submits = append(submits, key)
		}
	}
	for _, key := range submits {
		if err := s.validateEndpoint(key, s.Endpoints[key]); err != nil {
			return err
		}
		if err := s.validateAsync(key, s.Endpoints[key]); err != nil {
			return err
		}
	}
	for _, key := range polls {
		if err := s.validateEndpoint(key, s.Endpoints[key]); err != nil {
			return err
		}
		if !s.pollReferenced(key, submits) {
			return fieldErr("endpoints."+key, "轮询端点没有被任何提交端点引用")
		}
	}
	return nil
}

// pollReferenced 判断轮询端点是否被某个提交端点的 async.poll 引用。
//
// 孤儿 poll 永远不会被调用：配置看起来"完整"，运行期却永远拿不到结果，
// 只能靠这条校验在保存期挡住。
func (s *Spec) pollReferenced(pollKey string, submits []string) bool {
	for _, base := range submits {
		if ep := s.Endpoints[base]; ep.Async != nil && ep.Async.Poll == pollKey {
			return true
		}
	}
	return false
}

// validateAsync 校验提交端点的 async 声明（形态与端点相位必须相容）。
//
// 三条规则，每条都对应一个真实故障：
//  1. 异步提交端点必须声明 async.poll —— 否则提交成功但永远取不回结果；
//  2. 异步提交端点**不能**用 bridge —— 那是分钟级任务，一个 HTTP 请求等不到，
//     必须交给 worker 的任务队列；
//  3. 同步端点声明 async 时必须 bridge —— 同步端点没有 tasks 行可挂，
//     声明成 task 会写出一条永远不会被轮询的任务。
func (s *Spec) validateAsync(key string, ep Endpoint) error {
	fact, ok := apidoc.SpecEndpointByKey(key)
	if !ok {
		return nil // validateEndpoint 已给出"不在允许清单"的精确错误
	}
	prefix := "endpoints." + key
	if ep.Async == nil {
		if fact.Async {
			return fieldErr(prefix+".async",
				fmt.Sprintf("%s 是异步端点，必须声明 async.poll（否则提交后无法取回结果）", key))
		}
		return nil
	}
	if ep.Async.Mode != "" && ep.Async.Mode != AsyncModeTask && ep.Async.Mode != AsyncModeBridge {
		return fieldErr(prefix+".async.mode", "mode 只能是 task（平台排队轮询）或 bridge（本次请求内等待）")
	}
	if ep.Async.Poll != PollKey(key) {
		return fieldErr(prefix+".async.poll", fmt.Sprintf("轮询端点必须是 %q", PollKey(key)))
	}
	if _, ok := s.Endpoints[ep.Async.Poll]; !ok {
		return fieldErr(prefix+".async.poll", fmt.Sprintf("轮询端点 %q 未在规格中声明", ep.Async.Poll))
	}
	if fact.Async && ep.Async.IsBridge() {
		return fieldErr(prefix+".async.mode",
			fmt.Sprintf("%s 是异步提交端点，只能 mode=task（由平台任务队列轮询）；bridge 只用于同步端点", key))
	}
	if !fact.Async && !fact.AcceptsAsync && !ep.Async.IsBridge() {
		return fieldErr(prefix+".async.mode",
			fmt.Sprintf("%s 是同步端点，声明 async 时必须 mode=bridge（提交后在本次请求内等到结果）", key))
	}
	if ep.Async.IsBridge() {
		return s.validateBridge(key, ep)
	}
	// 走到这里只剩 task 形态。两步响应形状的端点（AcceptsAsync，目前只有
	// images/generations）在**不传 async 时**仍然是同步调用，那份等待由同一条
	// poll 声明支撑 —— 所以它的必备条件与 bridge 完全相同，必须一起校验。
	// 只校验 task 形态的话，保存能过、同步调用时才发现 poll 没声明 result。
	if fact.AcceptsAsync {
		return s.validateBridge(key, ep)
	}
	// task 形态的节奏由 worker 统一调度：允许 timeout_secs / interval_ms
	// 等于给运营一个永远不生效的开关（他以为调快了，实际毫无变化）。
	if ep.Async.TimeoutSecs != 0 || ep.Async.IntervalMs != 0 {
		return fieldErr(prefix+".async",
			"timeout_secs / interval_ms 只属于 mode=bridge；task 形态的轮询节奏由平台统一调度")
	}
	return nil
}

// validateBridge 校验同步桥接的必备条件。
func (s *Spec) validateBridge(key string, ep Endpoint) error {
	prefix := "endpoints." + key
	if ep.Extract.TaskID == "" {
		return fieldErr(prefix+".extract.task_id", "bridge 形态必须声明 extract.task_id（从提交响应里取上游任务号）")
	}
	// 产物交付形状只认端点事实：binary 端点回字节，图像生成端点回 JSON 直链。
	// 其余 JSON 契约（rerank / moderation / embeddings）无法推导产物结构，
	// 允许桥接等于让适配器猜一个形状出来。
	fact, ok := apidoc.SpecEndpointByKey(key)
	if ok && fact.Artifact() == apidoc.ArtifactNone {
		return fieldErr(prefix+".async.mode",
			fmt.Sprintf("%s 的响应契约无法承载桥接产物（仅二进制端点与图像生成端点支持 bridge）", key))
	}
	pollPrefix := "endpoints." + ep.Async.Poll
	pollEP := s.Endpoints[ep.Async.Poll]
	if pollEP.Extract.Result == "" && pollEP.Extract.Results.IsZero() {
		return fieldErr(pollPrefix+".extract", "桥接必须声明 result 或 result_urls（产物链接的来源）")
	}
	if d := ep.Async.TimeoutSecs; d != 0 && (d < 1 || d > MaxBridgeTimeoutSecs) {
		return fieldErr(prefix+".async.timeout_secs", fmt.Sprintf("超时上限需在 1–%d 秒之间", MaxBridgeTimeoutSecs))
	}
	if i := ep.Async.IntervalMs; i != 0 && (i < MinBridgeIntervalMs || i > MaxBridgeIntervalMs) {
		return fieldErr(prefix+".async.interval_ms",
			fmt.Sprintf("轮询间隔需在 %d–%d 毫秒之间", MinBridgeIntervalMs, MaxBridgeIntervalMs))
	}
	return nil
}

// pathPlaceholders 取出 path 里的占位符名（按出现顺序）。
func pathPlaceholders(p string) []string {
	out := make([]string, 0, 2)
	for _, m := range pathVarRe.FindAllStringSubmatch(p, -1) {
		out = append(out, m[1])
	}
	return out
}

func containsStr(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// leaksUpstreamHint 判断说明文字是否泄漏了上游地址/密钥前缀。
func leaksUpstreamHint(s string) bool {
	l := strings.ToLower(s)
	for _, bad := range []string{"http://", "https://", "/api/", "sk-", "bearer "} {
		if strings.Contains(l, bad) {
			return true
		}
	}
	return false
}

func (s *Spec) validateEndpoint(key string, ep Endpoint) error {
	prefix := "endpoints." + key
	poll := IsPollKey(key)

	var fact apidoc.SpecEndpoint
	if poll {
		baseKey := BaseKey(key)
		baseFact, ok := apidoc.SpecEndpointByKey(baseKey)
		if !ok {
			return fieldErr(prefix, fmt.Sprintf("轮询端点 %q 没有对应的已知端点", key))
		}
		// 允许轮询的三种提交端点：原生异步（PhaseSubmit）、声明了同步桥接的同步端点、
		// 以及两步响应端点（AcceptsAsync，声明了 mode=task 时同步面仍要靠这条 poll 等结果）。
		baseEP, declared := s.Endpoints[baseKey]
		bridge := declared && baseEP.Async.IsBridge()
		twoFaced := declared && baseEP.Async.IsTask() && baseFact.AcceptsAsync
		if !baseFact.Async && !bridge && !twoFaced {
			return fieldErr(prefix, fmt.Sprintf("%s 不是异步端点，也没有声明 async.mode=bridge，不能有轮询端点", baseKey))
		}
		fact = baseFact
		fact.Async = false
	} else {
		f, ok := apidoc.SpecEndpointByKey(key)
		if !ok {
			return fieldErr(prefix, fmt.Sprintf("端点 %q 不在允许清单内（可用端点见 schema 目录）", key))
		}
		if !f.SpecSupported {
			return fieldErr(prefix, fmt.Sprintf("端点 %q 不能由规格承载：%s", key, f.UnsupportedReason))
		}
		fact = f
	}

	// method / path
	method := strings.ToUpper(strings.TrimSpace(ep.Method))
	if method == "" {
		method = fact.Method
	}
	if method != "POST" && method != "GET" {
		return fieldErr(prefix+".method", "method 只能是 POST 或 GET")
	}
	// 扩展字段必须**先**校验：path 里的占位符来源就是它们的名字。
	// 轮询端点不接收调用方参数，所以在下面单独拒绝（不在这里校验"是否被消费"）。
	pathVars := map[string]bool{"upstream_model": true}
	if len(ep.RequestFields) > 0 && !poll {
		if err := validateRequestFields(prefix, key, ep); err != nil {
			return err
		}
		for _, f := range ep.RequestFields {
			pathVars[f.Name] = true
		}
	}
	if err := validateUpstreamPath(ep.Path, poll, pathVars); err != nil {
		return fieldErr(prefix+".path", err.Error())
	}
	// 规格只能重建 JSON 请求体；multipart 端点本身 SpecSupported=false，
	// 允许 content_type=multipart 等于给运营一个永远走不到的分支。
	if ep.ContentType != "" && ep.ContentType != "application/json" {
		return fieldErr(prefix+".content_type", "content_type 只支持 application/json")
	}

	// auth
	if ep.Auth != nil {
		if err := validateAuth(*ep.Auth); err != nil {
			return fieldErr(prefix+".auth", err.Error())
		}
		// body 鉴权写在 buildBody 里，而没有 body 规则时 buildBody 根本不会被调用
		// （见 adapter.forward）。缺了这条校验，配置看起来完全正常，请求里却没有密钥，
		// 上游 401 会被记成「渠道故障」。
		if strings.EqualFold(strings.TrimSpace(ep.Auth.In), "body") && ep.Body == nil {
			return fieldErr(prefix+".auth.in",
				"body 鉴权需要同时声明 body 规则（否则密钥不会被写进请求体）")
		}
	}
	if len(ep.Query) > MaxStaticQuery {
		return fieldErr(prefix+".query", fmt.Sprintf("常量查询参数最多 %d 个", MaxStaticQuery))
	}
	for k := range ep.Query {
		if !identRe.MatchString(k) {
			return fieldErr(prefix+".query", fmt.Sprintf("查询参数名 %q 不合法", k))
		}
	}

	// body
	//
	// passthrough 对**所有非轮询端点**开放：它的语义是「映射之后，未声明的字段原样
	// 转发」，与平台自身的透传口径一致。此前只允许 chat/completions，导致运营在
	// 图片/视频渠道上无路可走 —— 只能逐字段声明，上游一加参数就得改配置。
	if ep.Passthrough && poll {
		return fieldErr(prefix+".passthrough", "轮询端点不接受 passthrough（结果由 extract 解析）")
	}
	if ep.Body != nil {
		if err := validateBody(prefix+".body", *ep.Body); err != nil {
			return err
		}
		if !ep.Passthrough && len(ep.Body.Drop) > 0 {
			// Body 非透传时是「白名单重建」，请求里没有的字段本来就不会被复制，
			// drop 无从生效 —— 允许它等于给运营一个永远不报错的死开关。
			return fieldErr(prefix+".body.drop", "drop 只能与 passthrough 一起使用（非透传模式按白名单重建请求体）")
		}
	}

	// extract / errors / status_map
	if poll {
		if ep.Passthrough || ep.Body != nil {
			return fieldErr(prefix, "轮询端点不接受 body/passthrough 规则")
		}
		if len(ep.RequestFields) > 0 {
			return fieldErr(prefix+".request_fields", "轮询端点不接受 request_fields（它不接收调用方参数）")
		}
		if ep.Async != nil {
			return fieldErr(prefix+".async", "轮询端点不能再声明 async")
		}
		if err := validateStatusMap(prefix+".status_map", ep.StatusMap); err != nil {
			return err
		}
		if ep.Extract.Status == "" {
			return fieldErr(prefix+".extract.status", "轮询端点必须声明 extract.status")
		}
	} else if fact.Async {
		if ep.Extract.TaskID == "" {
			return fieldErr(prefix+".extract.task_id", "异步提交端点必须声明 extract.task_id")
		}
		if len(ep.StatusMap) > 0 {
			return fieldErr(prefix+".status_map", "status_map 只属于轮询端点")
		}
	} else if ep.Async.IsBridge() {
		// 桥接：产物取值在轮询端点上（validateBridge 已校验 download/result），
		// 提交端点只需要任务号，不该再要求 result/text。
		if len(ep.StatusMap) > 0 {
			return fieldErr(prefix+".status_map", "status_map 只属于轮询端点")
		}
	} else if !ep.Passthrough && ep.Extract.Result == "" && ep.Extract.Results.IsZero() && ep.Extract.Text == "" {
		return fieldErr(prefix+".extract", "同步端点至少声明一个结果取值（result / result_urls / text），或标记 passthrough")
	}
	// 产物选择器：where 只对数组路径有意义，且只做元素内精确相等。
	if !ep.Extract.Results.IsZero() {
		if err := validateSelector(prefix+".extract.result_urls", ep.Extract.Results); err != nil {
			return err
		}
	}
	// duration_unit 只有配合 duration 才有意义（否则是个永远不生效的开关）。
	if ep.Extract.DurationUnit != "" && ep.Extract.Duration == "" {
		return fieldErr(prefix+".extract.duration_unit",
			"只有声明了 extract.duration 才能指定 duration_unit")
	}
	if u := ep.Extract.DurationUnit; u != "" && u != "secs" && u != "ms" {
		return fieldErr(prefix+".extract.duration_unit", "duration_unit 只能是 secs 或 ms")
	}

	paths := [][2]string{
		{"extract.task_id", ep.Extract.TaskID},
		{"extract.status", ep.Extract.Status},
		{"extract.progress", ep.Extract.Progress},
		{"extract.error", ep.Extract.Error},
		{"extract.result", ep.Extract.Result},
		{"extract.text", ep.Extract.Text},
		{"extract.duration", ep.Extract.Duration},
		{"errors.code_path", errCodePath(ep.Errors)},
		{"errors.message_path", errMsgPath(ep.Errors)},
	}
	for _, pair := range paths {
		if pair[1] == "" {
			continue
		}
		if err := validateJSONPath(pair[1], prefix+"."+pair[0]); err != nil {
			return err
		}
	}
	if ep.Errors != nil {
		switch ep.Errors.Success {
		case "", "http_2xx":
		case "body_code":
			if ep.Errors.CodePath == "" || len(ep.Errors.OKCodes) == 0 {
				return fieldErr(prefix+".errors", "success=body_code 时必须同时配置 code_path 与 ok_codes")
			}
		default:
			return fieldErr(prefix+".errors.success", "success 只能是 http_2xx 或 body_code")
		}
	}
	return nil
}
