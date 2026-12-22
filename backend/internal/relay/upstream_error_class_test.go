package relay

import (
	"errors"
	"strings"
	"testing"
)

func TestClassifyUpstreamRejection(t *testing.T) {
	quota := ClassifyUpstreamRejection("Grsai 拒绝了本次参数：insufficient credits")
	if quota == nil || !IsQuotaError(quota) {
		t.Fatalf("余额不足应归类为额度错误，实际 %v", quota)
	}
	if errors.Is(quota, ErrCallerParam) {
		t.Fatal("额度错误不能是调用方参数错")
	}
	for _, text := range []string{"content risk", "内容安全", "sensitive", "inappropriate content", "blocked"} {
		content := ClassifyUpstreamRejection(text)
		if content == nil || !IsContentError(content) {
			t.Fatalf("%q 应归类为内容错误，实际 %v", text, content)
		}
		if !errors.Is(content, ErrCallerParam) {
			t.Fatalf("%q 内容错误仍需保持对外 400 语义", text)
		}
	}
	if got := ClassifyUpstreamRejection("参数 duration 超出范围"); got != nil {
		t.Fatalf("普通 400 不应被细分，实际 %v", got)
	}
}

func TestTaskUserMessage(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"额度", &UpstreamQuotaError{Note: "insufficient credits"}, "模型服务额度暂时不足"},
		{"内容", &UpstreamContentError{Note: "content risk"}, "生成内容未被模型服务接受"},
		{"可读参数", &CallerParamError{Msg: "多模态模式至少需要 1 张参考图"}, "多模态模式至少需要 1 张参考图"},
		{"含技术细节", &CallerParamError{Msg: "Grsai 拒绝了本次参数（HTTP 400）：boom"}, "请求参数未被模型服务接受"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := TaskUserMessage(c.err)
			if !strings.Contains(got, c.want) {
				t.Fatalf("期望包含 %q，实际 %q", c.want, got)
			}
			if !IsUserSafeMessage(got) {
				t.Fatalf("输出必须满足渲染层 L1 规则：%q", got)
			}
		})
	}
}
