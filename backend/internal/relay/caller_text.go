package relay

import "net/http"

// 对外错误文案统一出口（L1）：不包含上游、渠道、HTTP 状态码、内部码等供应链/实现细节。
// 原始错误只写 call_io / 日志；调用方按规则得到的文案必须只描述「发生了什么 + 怎么办」。
const (
	callerTextParamInvalid      = "请求参数不合法，请调整后重试"
	callerTextBodyTooLarge      = "请求内容过大，请压缩或拆分后重试"
	callerTextNotFound          = "请求的内容不存在，请检查后重试"
	callerTextUnavailable       = "服务暂时不可用，本次未扣费，请稍后重试"
	callerTextResultUnknown     = "请求结果未知，请先确认任务状态后再操作，避免重复提交"
	callerTextStreamInterrupted = "生成过程已中断，请重试"
	callerTextEmptyStream       = "服务未返回有效结果，本次未扣费"
	callerTextResponseInvalid   = "服务响应异常，请稍后重试"
)

func friendlyUpstreamStatusMessage(status int) string {
	switch status {
	case http.StatusTooManyRequests:
		return "请求过于频繁，请稍后重试"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return callerTextParamInvalid
	case http.StatusRequestEntityTooLarge:
		return callerTextBodyTooLarge
	case http.StatusNotFound:
		return callerTextNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return callerTextUnavailable
	default:
		return callerTextResponseInvalid
	}
}

func friendlyCallerMessage(status int) string {
	if status == http.StatusRequestEntityTooLarge {
		return callerTextBodyTooLarge
	}
	if status == http.StatusNotFound {
		return callerTextNotFound
	}
	return callerTextParamInvalid
}
