package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/netguard"
	"lingdong-api/internal/relay"
	specdsl "lingdong-api/internal/relay/spec"
	specsvc "lingdong-api/internal/service/spec"
)

/* ------------------------------ 校验与探针 ------------------------------ */

func toolValidateDraft(env *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Operations json.RawMessage `json:"operations"`
		// Mode 决定校验深度：shape 只查结构与 spec DSL 语法（分块用），full 是完整预演。
		Mode string `json:"mode"`
	}
	if err := strictUnmarshal(args, &in); err != nil {
		return toolFieldError("operations", "operations 必须是数组："+err.Error()), nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(in.Operations, &raw); err != nil {
		return toolFieldError("operations", "operations 必须是数组"), nil
	}
	if len(raw) == 0 {
		return toolFieldError("operations", "至少给一个操作"), nil
	}
	if len(raw) > maxDraftOps {
		return toolFieldError("operations", fmt.Sprintf("一次最多预演 %d 个操作，请拆开校验", maxDraftOps)), nil
	}

	// 与服务端提案完全同一条路径：DecodePlan → ValidateStructure → trialApply。
	// 不另写校验器：两处规则一旦分叉，就回到"预演通过、提交被拒"。
	planJSON, err := json.Marshal(map[string]any{"summary": "草稿预演", "operations": in.Operations})
	if err != nil {
		return toolError("invalid_arguments", err.Error(), "operations"), nil
	}
	plan, err := DecodePlan(planJSON)
	if err != nil {
		return map[string]any{"ok": false, "code": "plan_invalid", "field": "operations", "message": err.Error()}, nil
	}
	// mode=shape：只校验结构与 spec DSL 语法（跳过跨操作规则、不试跑）。
	// 它存在的理由很具体：模型一次性写 3.6KB、深 11 层的 JSON 时最容易错在括号，
	// 而分块时第 1 块只有 spec、必然触发"新建模型必须带绑定"这类跨操作规则。
	shape := strings.EqualFold(strings.TrimSpace(in.Mode), "shape")
	if in.Mode != "" && !shape && !strings.EqualFold(strings.TrimSpace(in.Mode), "full") {
		return toolFieldError("mode", `mode 只能是 "full"（默认）或 "shape"`), nil
	}
	if err := plan.ValidateStructureWith(ProposalKindChange, StructureOptions{SkipCrossOp: shape}); err != nil {
		return draftResultOf(err), nil
	}
	if shape {
		return map[string]any{
			"ok": true, "mode": "shape", "operations": len(plan.Operations),
			"skipped":  []string{"cross_op_bindings", "cross_op_channel_key", "db_facts", "trial_apply"},
			"warnings": []string{},
			// 明确写出「没查库」：否则模型会把「空的 warnings」误解成「一定可用」。
			"warnings_note": "shape 模式不查库，不做模型承接预检；需要确认时请用 mode=\"full\"",
			"note":          "结构与规格语法通过。这只是分块自检：跨操作规则（新建模型必须带绑定、channel_key 只能指向本提案新建的渠道）和库内事实还没校验，全部操作凑齐后必须再用 mode=\"full\" 跑一次。",
		}, nil
	}
	ctx := context.Background()
	if env != nil && env.Ctx != nil {
		ctx = env.Ctx
	}
	if db.DB == nil {
		return map[string]any{"ok": false, "code": "db_error", "message": "预演需要数据库，当前不可用"}, nil
	}
	warnings, err := trialApply(ctx, plan)
	if err != nil {
		return draftResultOf(err), nil
	}

	entities := make([]string, 0, len(plan.Operations))
	seen := map[string]bool{}
	for _, op := range plan.Operations {
		if !seen[op.Entity] {
			seen[op.Entity] = true
			entities = append(entities, op.Entity)
		}
	}
	// warnings 恒为数组：AI 会直接取 len()，null 会让它以为没有这个字段。
	if warnings == nil {
		warnings = []string{}
	}
	return map[string]any{
		"ok": true, "mode": "full", "operations": len(plan.Operations), "entities": entities,
		"warnings": warnings,
		"note": "预演通过：与提交提案走同一套校验（事务内真跑一遍再回滚），可以直接 propose_change。" +
			"warnings 非空表示配置合法但首次调用可能失败（例如渠道承接不了该模型），请原样转述给用户，不要自己改写渠道私有配置。",
	}, nil
}

// maxDraftOps 与默认 MaxSteps 对齐：一次校验吃掉整轮预算就没法再改。
const maxDraftOps = 12

// draftResultOf 把预演错误转成工具结果：校验错误带 field，其它视为环境问题。
//
// 区分这两类是刻意的：把 DB 故障报成 plan_invalid，模型会反复重写草稿，
// 而真正要做的只是稍后重试。
func draftResultOf(err error) map[string]any {
	var ve *ValidationError
	if errors.As(err, &ve) {
		out := map[string]any{
			"ok": false, "code": "plan_invalid",
			"index": ve.Index, "message": ve.Error(),
		}
		if ve.Field != "" {
			out["field"] = ve.Field
		}
		return out
	}
	return map[string]any{
		"ok": false, "code": "db_error",
		"message": "预演需要数据库，当前不可用：" + err.Error(),
	}
}

// dryRunDraft 是对候选渠道的零成本探测。
//
// 零副作用是硬要求：不建渠道、不冻结额度、不写 usages/call_io/tasks、不扣上游钱。
// 实现上只调适配器的 Test（它就是"鉴权 + 可达性"的探针，且各适配器都已按
// `__probe__` 路径实现成不产生业务数据）。
func toolDryRunDraft(env *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		AdapterID string          `json:"adapter_id"`
		BaseURL   string          `json:"base_url"`
		APIKey    string          `json:"api_key"`
		Spec      json.RawMessage `json:"spec"`
		Probe     string          `json:"probe"`
	}
	if err := strictUnmarshal(args, &in); err != nil {
		return toolError("invalid_arguments", err.Error(), ""), nil
	}
	res, err := DryRun(env.Ctx, DryRunInput{
		AdapterID: in.AdapterID, BaseURL: in.BaseURL, APIKey: in.APIKey,
		Spec: in.Spec, Probe: in.Probe,
	})
	if err != nil {
		if errors.Is(err, ErrDryRunBlocked) {
			return toolError("dry_run_blocked",
				"目标地址不被允许：只允许公网 http/https（自建内网需由运维开启 LD_UPSTREAM_ALLOW_PRIVATE）", "base_url"), nil
		}
		if fe := asToolError(err); fe != nil {
			return fe, nil
		}
		return map[string]any{"ok": false, "code": "dry_run_failed", "message": err.Error()}, nil
	}
	cached := recordProbe(env, &in, res)
	out := map[string]any{
		"ok": res.OK, "status": res.Status, "latency_ms": res.LatencyMS,
		"checks": res.Checks, "ref": res.Ref,
	}
	if cached {
		out["cached"] = true
		out["note"] = "同一会话内该地址与密钥已探测通过（24 小时内有效），本次结果沿用上次凭据。"
	}
	return out, nil
}

// recordProbe 把探测结果写进 agent_dry_runs（**凭据的唯一来源**）。
//
// 为什么不再存 run 内存：那份记录只在"同一轮里先探测再 propose_change"时才会
// 被快照进提案，运营分两步做（这轮探、下轮提）就一条都不剩 —— 表现就是
// "明明探过了，点应用还是要求探测"。
//
// 写失败只记日志、不改结论：探测本身是只读操作，凭据写不进去应由闸门在
// apply 时拒绝，而不是把"上游其实通了"报成失败。
func recordProbe(env *toolEnv, in *struct {
	AdapterID string          `json:"adapter_id"`
	BaseURL   string          `json:"base_url"`
	APIKey    string          `json:"api_key"`
	Spec      json.RawMessage `json:"spec"`
	Probe     string          `json:"probe"`
}, res *DryRunResult) bool {
	if env == nil || db.DB == nil {
		return false
	}
	// 键必须由 probeKeyOf 算（与读取侧同一条路径）：早前这里自己算一遍、
	// 读取侧又算一遍且漏了 sessionID，指纹恒不相等 —— 闸门永远报"密钥已更换"。
	adapter := strings.TrimSpace(in.AdapterID)
	base, fp := probeKeyOf(env.SessionID, adapter, in.BaseURL, in.APIKey)
	rec := &model.AgentDryRun{
		SessionID: env.SessionID, RunID: env.RunID, MessageID: env.MessageID,
		AdapterID: adapter, BaseURL: base,
		KeyFP: fp,
		OK:    res.OK, Status: res.Status,
		Message:   clipText(res.UpstreamMessage, 400),
		LatencyMS: res.LatencyMS, Ref: res.Ref,
		CreatedAt: time.Now(),
	}
	cached, err := RecordDryRun(env.Ctx, rec)
	if err != nil {
		logger.L().Warn("探测凭据落库失败（apply 会要求重探）",
			zap.Uint64("session_id", env.SessionID), zap.String("base_url", base), zap.Error(err))
		return false
	}
	return cached
}

/* ------------------------------ 辅助 ------------------------------ */

// DryRunInput 是一次候选渠道探测的入参。
type DryRunInput struct {
	AdapterID string
	BaseURL   string
	APIKey    string
	// Spec 是内联的规格 DSL（规格尚未落库时用它建临时适配器）。
	Spec  json.RawMessage
	Probe string
}

// DryRunResult 是探测结果（形状对齐方案 §2.3.4）。
//
// 注意：凭据不在这里 —— 它由 recordProbe 直接写 agent_dry_runs（唯一来源）。
// 曾经这里是 DryRunRecord，随提案一起落 dry_run 快照，跨轮即丢。
type DryRunResult struct {
	OK              bool          `json:"ok"`
	Status          int           `json:"status"`
	LatencyMS       int           `json:"latency_ms"`
	UpstreamMessage string        `json:"upstream_message"`
	Checks          []DryRunCheck `json:"checks"`
	// Ref 是一次成功探测的追溯码（展示用，**不参与**闸门判定）。
	Ref string `json:"ref,omitempty"`
}

// DryRunCheck 是一条探测项。
type DryRunCheck struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

var (
	ErrDryRunBlocked = errors.New("agent: 目标地址不被允许（内网/回环/非 http(s)）")
	ErrDryRunAdapter = errors.New("agent: 适配器不可用")
)

// DryRun 对候选渠道做一次零成本探测（不出业务请求、不落任何表）。
func DryRun(ctx context.Context, in DryRunInput) (*DryRunResult, error) {
	adapterID := strings.TrimSpace(in.AdapterID)
	base := strings.TrimSpace(in.BaseURL)
	if adapterID == "" || base == "" {
		return nil, errors.New("adapter_id 与 base_url 必填")
	}
	// 出站前必须过 netguard：模型（或被文档注入的模型）可以随手填一个地址，
	// 不校验就等于给它一个探测内网/回环/云元数据的内网穿透工具。
	// 自建上游由运维用 LD_UPSTREAM_ALLOW_PRIVATE=1 显式放行，与渠道保存同一口径。
	if err := netguard.ValidateURL(base, netguard.PolicyFromEnv()); err != nil {
		return nil, fmt.Errorf("%w：%s", ErrDryRunBlocked, base)
	}
	adapter, ok := relay.GetAdapter(adapterID)
	if !ok {
		// 内联 DSL：规格还没落库时也能探（否则"先探再提案"这个顺序根本走不通）。
		if slug, isSpec := specsvc.SlugOf(adapterID); isSpec && len(in.Spec) > 0 {
			sp, err := specdsl.Decode(in.Spec)
			if err != nil {
				return nil, err
			}
			if sp.Slug == "" {
				sp.Slug = slug
			}
			adapter = specdsl.New(sp)
		} else {
			return nil, fmt.Errorf("%w: %s", ErrDryRunAdapter, adapterID)
		}
	}
	ch := &model.Channel{AdapterID: adapterID, BaseURL: base}
	cfg := relay.ChannelConfigFor(ch, strings.TrimSpace(in.APIKey))

	started := time.Now()
	res := &DryRunResult{
		Checks: []DryRunCheck{{Name: "config", OK: true}},
	}
	err := adapter.Test(ctx, cfg)
	res.LatencyMS = int(time.Since(started).Milliseconds())
	if err != nil {
		msg := err.Error()
		res.OK = false
		res.UpstreamMessage = clipText(msg, 200)
		code := classifyProbeError(msg)
		res.Status = code
		res.Checks = append(res.Checks,
			DryRunCheck{Name: "reachability", OK: code != 0 && code != 401 && code != 403 && code != 404},
			DryRunCheck{Name: "auth", OK: code != 401 && code != 403})
		return res, nil
	}
	res.OK = true
	res.Status = 200
	res.Checks = append(res.Checks,
		DryRunCheck{Name: "reachability", OK: true}, DryRunCheck{Name: "auth", OK: true})
	// 凭据只对"这次探测本身"有意义：不存密钥，只存足够证明"探过"的信息。
	sum := fmt.Sprintf("%s|%s|%d", adapterID, base, time.Now().UnixMilli())
	res.Ref = "dry:" + shortHash(sum)
	return res, nil
}

// classifyProbeError 从适配器的错误文案里识别状态码语义。
//
// 只能靠文案：各适配器的 Test 返回的是 error，没有携带 Code。
// 这里刻意保守——认不出就返回 0（未知），不要假装知道。
func classifyProbeError(msg string) int {
	low := strings.ToLower(msg)
	for _, pair := range []struct {
		token string
		code  int
	}{
		{"401", 401}, {"403", 403}, {"404", 404}, {"429", 429}, {"500", 500}, {"502", 502}, {"503", 503},
		{"unauthorized", 401}, {"forbidden", 403}, {"鉴权失败", 401}, {"not found", 404},
		{"timeout", 0}, {"超时", 0}, {"connect", 0}, {"连通失败", 0},
	} {
		if strings.Contains(low, pair.token) {
			return pair.code
		}
	}
	return 0
}
