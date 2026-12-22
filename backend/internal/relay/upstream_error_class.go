package relay

import (
	"errors"
	"strings"
)

// UpstreamQuotaError 表示「上游账户余额/额度不足」。
//
// 为什么要与 CallerParamError 分开：上游（如 Grsai）在余额不足时返回 HTTP 400，
// 若一律按参数错处理，任务会被立即判成「参数不合法」且不再尝试其他候选渠道。
// 余额不足属于渠道级问题（Class=upstream），应参与候选 failover 与渠道健康计数，
// 对用户则只展示可读的 L1 文案（「模型服务额度暂时不足」）。
type UpstreamQuotaError struct {
	Note string
}

func (e *UpstreamQuotaError) Error() string {
	if e == nil || e.Note == "" {
		return "上游额度不足"
	}
	return e.Note
}

// Class 实现 outcome.go 的 errKind：按上游故障处理（记录渠道健康，不冷却密钥）。
func (e *UpstreamQuotaError) Class() string { return "upstream" }

// UpstreamContentError 表示「内容安全/审核拒绝」。
//
// 归因是调用方问题（不记渠道健康），但调用方应改提示词/素材，而不是重试其他渠道，
// 因此不实现 ErrCallerParam，由任务执行器单独映射为用户可读文案。
type UpstreamContentError struct {
	Note string
}

func (e *UpstreamContentError) Error() string {
	if e == nil || e.Note == "" {
		return "内容未通过审核"
	}
	return e.Note
}

func (e *UpstreamContentError) Class() string { return "caller" }

// Unwrap 让同步入口仍按「调用方参数错」映射为 400 invalid_param（既有 API 语义不变）。
func (e *UpstreamContentError) Unwrap() error { return ErrCallerParam }

var quotaMarkers = []string{
	"insufficient credit", "insufficient balance", "insufficient fund",
	"insufficient quota", "insufficient_quota", "quota exceeded", "quota exhausted",
	"out of credits", "no balance", "no credit", "balance is not enough",
	"余额不足", "额度不足", "积分不足", "欠费", "请充值",
}

// ClassifyUpstreamRejection 把上游 400/422 的拒绝原因细分出「额度不足 / 内容审核」。
//
// 只识别明确的业务语义，其余返回 nil，由调用方沿用原来的 CallerParamError（通用 400
// 仍视为参数错，保持既有契约与测试语义）。内容审核判定复用 IsModerationRejection，
// 不在这里维护第二份词表。
func ClassifyUpstreamRejection(detail string) error {
	lower := strings.ToLower(detail)
	for _, marker := range quotaMarkers {
		if strings.Contains(lower, marker) {
			return &UpstreamQuotaError{Note: detail}
		}
	}
	if IsModerationRejection(detail) {
		return &UpstreamContentError{Note: detail}
	}
	return nil
}

// IsQuotaError 判断错误链里是否有 UpstreamQuotaError。
func IsQuotaError(err error) bool {
	var target *UpstreamQuotaError
	return errors.As(err, &target)
}

// IsContentError 判断错误链里是否有 UpstreamContentError。
func IsContentError(err error) bool {
	var target *UpstreamContentError
	return errors.As(err, &target)
}
