package relay

import (
	"context"
	"errors"
	"testing"
)

// fakeAdapter 是测试用适配器。
type fakeAdapter struct{ name string }

func (f fakeAdapter) Name() string                               { return f.name }
func (f fakeAdapter) Caps() []string                             { return []string{"text"} }
func (f fakeAdapter) Test(context.Context, *ChannelConfig) error { return nil }
func (f fakeAdapter) Chat(context.Context, *ChannelConfig, *RelayRequest) (*RelayResponse, error) {
	return nil, nil
}
func (f fakeAdapter) Embeddings(context.Context, *ChannelConfig, *RelayRequest) (*RelayResponse, error) {
	return nil, nil
}
func (f fakeAdapter) Completions(context.Context, *ChannelConfig, *RelayRequest) (*RelayResponse, error) {
	return nil, nil
}
func (f fakeAdapter) StreamChat(context.Context, *ChannelConfig, *RelayRequest, func(SSEFrame) error) (*StreamResult, error) {
	return nil, nil
}
func (f fakeAdapter) Forward(context.Context, *ChannelConfig, *RelayRequest, string) (*RawResponse, error) {
	return nil, nil
}

// TestRegisterAndGet 校验注册后可取用。
func TestRegisterAndGet(t *testing.T) {
	if err := RegisterAdapter(fakeAdapter{name: "test-a"}); err != nil {
		t.Fatalf("注册失败: %v", err)
	}
	a, ok := GetAdapter("test-a")
	if !ok {
		t.Fatal("应能取到已注册适配器")
	}
	if a.Name() != "test-a" {
		t.Fatalf("取回的适配器名称不符: %s", a.Name())
	}
}

// TestRegisterDuplicate 校验同名重复注册被拒绝（不静默覆盖）。
func TestRegisterDuplicate(t *testing.T) {
	if err := RegisterAdapter(fakeAdapter{name: "test-dup"}); err != nil {
		t.Fatalf("首次注册失败: %v", err)
	}
	err := RegisterAdapter(fakeAdapter{name: "test-dup"})
	if !errors.Is(err, ErrAdapterRegistered) {
		t.Fatalf("重复注册应返回 ErrAdapterRegistered，实际: %v", err)
	}
}

// TestRegisterInvalid 校验空适配器/空名称被拒绝。
func TestRegisterInvalid(t *testing.T) {
	if err := RegisterAdapter(nil); err == nil {
		t.Fatal("nil 适配器应报错")
	}
	if err := RegisterAdapter(fakeAdapter{name: ""}); err == nil {
		t.Fatal("空名称适配器应报错")
	}
}

// TestGetMissing 校验未注册名称返回 false。
func TestGetMissing(t *testing.T) {
	if _, ok := GetAdapter("not-exist-xyz"); ok {
		t.Fatal("未注册适配器不应命中")
	}
}

// TestTaskStatusNormalizedResultURLs 锁死产物链接归一的唯一规则：
// ResultURLs 优先（去空保序），为空时折叠兼容字段 ResultURL。
func TestTaskStatusNormalizedResultURLs(t *testing.T) {
	cases := []struct {
		name string
		st   *TaskStatus
		want []string
	}{
		{"nil", nil, nil},
		{"仅兼容字段", &TaskStatus{ResultURL: " https://cdn/a.mp4 "}, []string{"https://cdn/a.mp4"}},
		{
			"多产物优先且去空保序",
			&TaskStatus{ResultURL: "https://cdn/ignored.mp4", ResultURLs: []string{" https://cdn/1.mp4 ", "", "  ", "https://cdn/2.mp4"}},
			[]string{"https://cdn/1.mp4", "https://cdn/2.mp4"},
		},
		{"全空", &TaskStatus{ResultURL: " ", ResultURLs: []string{"", "  "}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.st.NormalizedResultURLs()
			if len(got) != len(c.want) {
				t.Fatalf("产物链接 = %v，期望 %v", got, c.want)
			}
			for i := range c.want {
				if got[i] != c.want[i] {
					t.Fatalf("第 %d 项 = %q，期望 %q", i, got[i], c.want[i])
				}
			}
			if c.want == nil && got != nil {
				t.Fatalf("空结果应为 nil，实际 %#v", got)
			}
		})
	}
}

// fakeTaskStub 是只实现旧 TaskAdapter 签名的测试适配器。
type fakeTaskStub struct {
	name   string
	status *TaskStatus
	err    error
}

func (f fakeTaskStub) Name() string                               { return f.name }
func (f fakeTaskStub) Caps() []string                             { return []string{"video"} }
func (f fakeTaskStub) Test(context.Context, *ChannelConfig) error { return nil }
func (f fakeTaskStub) Chat(context.Context, *ChannelConfig, *RelayRequest) (*RelayResponse, error) {
	return nil, nil
}
func (f fakeTaskStub) Embeddings(context.Context, *ChannelConfig, *RelayRequest) (*RelayResponse, error) {
	return nil, nil
}
func (f fakeTaskStub) Completions(context.Context, *ChannelConfig, *RelayRequest) (*RelayResponse, error) {
	return nil, nil
}
func (f fakeTaskStub) StreamChat(context.Context, *ChannelConfig, *RelayRequest, func(SSEFrame) error) (*StreamResult, error) {
	return nil, nil
}
func (f fakeTaskStub) Forward(context.Context, *ChannelConfig, *RelayRequest, string) (*RawResponse, error) {
	return nil, nil
}
func (f fakeTaskStub) SubmitTask(context.Context, *ChannelConfig, *TaskSubmitRequest) (string, error) {
	return "up-1", nil
}
func (f fakeTaskStub) PollTask(context.Context, *ChannelConfig, string) (*TaskStatus, error) {
	return f.status, f.err
}

// fakeDetailedTaskStub 同时实现 DetailedTaskPoller，用于覆盖新签名分派分支。
type fakeDetailedTaskStub struct {
	fakeTaskStub
	detailedStatus *TaskStatus
}

func (f fakeDetailedTaskStub) PollTaskDetailed(context.Context, *ChannelConfig, *TaskPollRequest) (*TaskStatus, error) {
	return f.detailedStatus, nil
}

// TestPollTaskOfFoldsCompatResultURL 是「适配器只填 ResultURL」契约的边界回归：
// PollTaskOf 必须在唯一分派点把兼容字段折进 ResultURLs，否则只读 ResultURLs
// 的下游（画布统一任务执行器）会把上游已成功的任务判成空结果。
func TestPollTaskOfFoldsCompatResultURL(t *testing.T) {
	ctx := context.Background()
	legacy := fakeTaskStub{name: "legacy", status: &TaskStatus{Status: "succeeded", ResultURL: "https://cdn/v.mp4"}}
	st, err := PollTaskOf(ctx, legacy, nil, &TaskPollRequest{UpstreamTaskID: "up-1"})
	if err != nil {
		t.Fatalf("旧签名轮询失败：%v", err)
	}
	if len(st.ResultURLs) != 1 || st.ResultURLs[0] != "https://cdn/v.mp4" {
		t.Fatalf("ResultURL 未折进 ResultURLs：%#v", st)
	}

	detailed := fakeDetailedTaskStub{
		fakeTaskStub:   fakeTaskStub{name: "detailed"},
		detailedStatus: &TaskStatus{Status: "succeeded", ResultURL: "https://cdn/d.mp4"},
	}
	st2, err := PollTaskOf(ctx, detailed, nil, &TaskPollRequest{UpstreamTaskID: "up-2"})
	if err != nil {
		t.Fatalf("新签名轮询失败：%v", err)
	}
	if len(st2.ResultURLs) != 1 || st2.ResultURLs[0] != "https://cdn/d.mp4" {
		t.Fatalf("新签名分支未折进 ResultURLs：%#v", st2)
	}

	// 已有多产物时 ResultURLs 优先：不得被 ResultURL 覆盖或重复。
	multi := fakeTaskStub{
		name: "multi",
		status: &TaskStatus{
			Status:     "succeeded",
			ResultURL:  "https://cdn/first.mp4",
			ResultURLs: []string{"https://cdn/1.mp4", "https://cdn/2.mp4"},
		},
	}
	st3, err := PollTaskOf(ctx, multi, nil, &TaskPollRequest{UpstreamTaskID: "up-3"})
	if err != nil {
		t.Fatalf("多产物轮询失败：%v", err)
	}
	if len(st3.ResultURLs) != 2 || st3.ResultURLs[0] != "https://cdn/1.mp4" || st3.ResultURLs[1] != "https://cdn/2.mp4" {
		t.Fatalf("多产物列表被改写：%v", st3.ResultURLs)
	}
}
