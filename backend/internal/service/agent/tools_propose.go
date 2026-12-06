package agent

import (
	"encoding/json"
	"errors"
)

/* ------------------------------ 写工具（只写提案） ------------------------------ */

func toolProposeChange(env *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Summary    string          `json:"summary"`
		Operations json.RawMessage `json:"operations"`
		DocIDs     []uint64        `json:"doc_ids"`
	}
	if err := strictUnmarshal(args, &in); err != nil {
		return toolError("invalid_arguments", err.Error(), "operations"), nil
	}
	plan := map[string]any{"summary": in.Summary, "operations": json.RawMessage(in.Operations), "doc_ids": in.DocIDs}
	planJSON, err := json.Marshal(plan)
	if err != nil {
		return toolError("invalid_arguments", err.Error(), ""), nil
	}
	// 提案不再携带探测凭据：凭据由 dry_run_draft 直接落 agent_dry_runs，
	// apply 时按"会话 + 适配器 + 地址 + 密钥指纹"实时判定（跨轮有效）。
	prop, err := CreateProposal(env.Ctx, ProposalInput{
		SessionID: env.SessionID, MessageID: env.MessageID,
		Kind: "change", Plan: planJSON,
	})
	if err != nil {
		if ve, ok := err.(*ValidationError); ok {
			return map[string]any{
				"ok": false, "code": "plan_invalid", "message": ve.Error(),
				"field": ve.Field,
			}, nil
		}
		return map[string]any{"ok": false, "code": "propose_failed", "message": err.Error()}, nil
	}
	if env != nil {
		env.ProposedIDs = append(env.ProposedIDs, prop.ID)
	}
	added, changed, removed := DiffStats(json.RawMessage(prop.Diff))
	return map[string]any{
		"ok": true, "proposal_id": prop.ID, "status": prop.Status, "plan_hash": prop.PlanHash,
		"diff_stats": map[string]int{"added": added, "changed": changed, "removed": removed},
		"note":       "提案已生成，但**尚未生效**。需要运营在管理台确认后才会写入。",
	}, nil
}

func toolSubmitUnsupported(env *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Vendor           string   `json:"vendor"`
		Reasons          []string `json:"reasons"`
		RequiredFeatures []string `json:"required_features"`
	}
	if err := strictUnmarshal(args, &in); err != nil {
		return toolError("invalid_arguments", err.Error(), "reasons"), nil
	}
	// 用 Plan 结构体拼装，而不是 map：map 里多写一个键，DecodePlan 的严格解码
	// 就会把这条提案整条拒掉（这正是历史上 L3 结论 100% 失败的原因）。
	plan := Plan{
		Summary: "该上游需要新增内置适配器：" + in.Vendor,
		Unsupported: &UnsupportedPlan{
			Vendor:           in.Vendor,
			Reasons:          in.Reasons,
			RequiredFeatures: in.RequiredFeatures,
		},
	}
	planJSON, err := json.Marshal(plan)
	if err != nil {
		return toolError("invalid_arguments", err.Error(), ""), nil
	}
	prop, err := CreateProposal(env.Ctx, ProposalInput{
		SessionID: env.SessionID, MessageID: env.MessageID,
		Kind: ProposalKindUnsupported, Plan: planJSON,
	})
	if err != nil {
		return map[string]any{"ok": false, "code": "propose_failed", "message": err.Error()}, nil
	}
	if env != nil {
		env.ProposedIDs = append(env.ProposedIDs, prop.ID)
	}
	return map[string]any{"ok": true, "proposal_id": prop.ID, "kind": ProposalKindUnsupported}, nil
}

// Validator 形态的工具错误（供模型自我修正）。
func toolError(code, msg, field string) map[string]any {
	out := map[string]any{"ok": false, "code": code, "message": msg}
	if field != "" {
		out["field"] = field
	}
	return out
}

func toolFieldError(field, msg string) map[string]any {
	return toolError("invalid_arguments", msg, field)
}

// asToolError 把"地址被拦"之类的错误转成工具错误（不进重试循环）。
func asToolError(err error) map[string]any {
	if errors.Is(err, ErrDryRunBlocked) {
		return toolError("blocked_url", err.Error(), "base_url")
	}
	if errors.Is(err, ErrDryRunAdapter) {
		return toolError("adapter_unavailable", err.Error(), "adapter_id")
	}
	return nil
}
