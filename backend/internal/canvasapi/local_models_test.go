package canvasapi

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"lingdong-api/internal/pkg/errs"
)

// 入参校验是本地模型作业面的唯一边界：路径越界、类型拼错、幂等键缺失必须在这里被拒，
// 而不是等执行节点领到作业才炸。

func TestNormalizeLocalModelJobAccepts(t *testing.T) {
	in := localModelJobInput{
		RequestID: "  req-1  ",
		Kind:      "image",
		Source:    "assets/./in.png",
		Output:    "out//result.png",
		Options:   json.RawMessage(`{"operation":"lineArt","ink":"black"}`),
	}
	got, err := normalizeLocalModelJob(in)
	if err != nil {
		t.Fatalf("合法入参不应被拒：%v", err)
	}
	if got.RequestID != "req-1" {
		t.Fatalf("requestId 应去空白，得到 %q", got.RequestID)
	}
	if got.Source != "assets/in.png" || got.Output != "out/result.png" {
		t.Fatalf("路径应归一化，得到 source=%q output=%q", got.Source, got.Output)
	}
	if string(got.Options) != `{"operation":"lineArt","ink":"black"}` {
		t.Fatalf("options 应原样保留，得到 %s", got.Options)
	}
}

func TestNormalizeLocalModelJobDefaultsOptions(t *testing.T) {
	got, err := normalizeLocalModelJob(localModelJobInput{
		RequestID: "req-1", Kind: "image", Source: "a.png", Output: "b.png",
	})
	if err != nil {
		t.Fatalf("缺省 options 应被接受：%v", err)
	}
	if string(got.Options) != `{}` {
		t.Fatalf("缺省 options 应回落为空对象，得到 %s", got.Options)
	}
}

func TestNormalizeLocalModelJobRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		in   localModelJobInput
	}{
		{"缺幂等键", localModelJobInput{Kind: "image", Source: "a.png", Output: "b.png"}},
		{"幂等键超长", localModelJobInput{RequestID: strings.Repeat("x", 65), Kind: "image", Source: "a.png", Output: "b.png"}},
		{"类型不在白名单", localModelJobInput{RequestID: "r", Kind: "video2", Source: "a.png", Output: "b.png"}},
		{"已退役的视频作业", localModelJobInput{RequestID: "r", Kind: "video", Source: "a.mp4", Output: "b.mp4"}},
		{"options 不是对象", localModelJobInput{RequestID: "r", Kind: "image", Source: "a.png", Output: "b.png", Options: json.RawMessage(`[1,2]`)}},
		{"options 是 null", localModelJobInput{RequestID: "r", Kind: "image", Source: "a.png", Output: "b.png", Options: json.RawMessage(`null`)}},
		{"options 超上限", localModelJobInput{RequestID: "r", Kind: "image", Source: "a.png", Output: "b.png", Options: json.RawMessage(`{"pad":"` + strings.Repeat("x", localModelOptionsMaxBytes) + `"}`)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizeLocalModelJob(tc.in); !errors.Is(err, errLocalModelInput) {
				t.Fatalf("应判为入参无效，得到 %v", err)
			}
		})
	}
}

func TestNormalizeLocalModelJobRejectsPathsOutsideWorkspace(t *testing.T) {
	cases := []struct {
		name           string
		source, output string
	}{
		{"绝对路径", "/etc/passwd", "b.png"},
		{"上级逃逸", "../secret.png", "b.png"},
		{"空路径（画布根不是文件）", "", "b.png"},
		{"输出为空", "a.png", ""},
		{"盘符", "C:/a.png", "b.png"},
		{"控制字符", "a\nb.png", "b.png"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeLocalModelJob(localModelJobInput{
				RequestID: "r", Kind: "image", Source: tc.source, Output: tc.output,
			})
			if !errors.Is(err, errPathInvalid) {
				t.Fatalf("应判为路径不合法，得到 %v", err)
			}
		})
	}
}

// 两个 map 必须同步：新增/删除作业类型时只改一处，会出现「能提交但领不到」或「能领但不限并发」。
func TestLocalModelJobKindsMatchKindLimits(t *testing.T) {
	for kind := range localModelJobKinds {
		if _, ok := localModelKindLimits[kind]; !ok {
			t.Fatalf("作业类型 %q 在白名单里但没有并发上限", kind)
		}
	}
	for kind := range localModelKindLimits {
		if _, ok := localModelJobKinds[kind]; !ok {
			t.Fatalf("并发上限里的 %q 已不在作业白名单", kind)
		}
	}
}

// 三种「不可执行」的原因必须映射到三个不同的错误码：客户端动作不同，运维定位也不同。
func TestLocalModelGateDef(t *testing.T) {
	seen := map[string]bool{}
	for reason, want := range map[string]errs.Def{
		capabilityReasonWorkerDisabled:    errs.CanvasLocalModelDisabled,
		capabilityReasonNoOnlineWorker:    errs.CanvasLocalModelNoWorker,
		capabilityReasonCapNotReported:    errs.CanvasLocalModelNoWorker,
		capabilityReasonModelNotInstalled: errs.CanvasLocalModelNotInstalled,
	} {
		got := localModelGateDef(reason)
		if got.Code != want.Code {
			t.Fatalf("原因 %q 应映射为 %q，得到 %q", reason, want.Code, got.Code)
		}
		seen[got.Code] = true
	}
	if len(seen) != 3 {
		t.Fatalf("三种原因应给出三个不同的错误码，得到 %v", seen)
	}
}

// 逐条可执行性：主模型装好不等于能跑 —— 依赖必须齐全，且都在当前平台目录里。
func TestLocalModelCanRun(t *testing.T) {
	byID := map[string]localModelAsset{
		"main":   {ID: "main", Requires: []string{"part"}},
		"part":   {ID: "part"},
		"chain":  {ID: "chain", Requires: []string{"mid"}},
		"mid":    {ID: "mid", Requires: []string{"leaf"}},
		"leaf":   {ID: "leaf"},
		"orphan": {ID: "orphan", Requires: []string{"missing"}},
	}
	all := map[string]bool{"main": true, "part": true, "chain": true, "mid": true, "leaf": true, "orphan": true}
	cases := []struct {
		name      string
		id        string
		enabled   bool
		installed map[string]bool
		want      bool
	}{
		{"全部就绪", "main", true, all, true},
		{"主模型已装、依赖未装", "main", true, map[string]bool{"main": true}, false},
		{"传递依赖未装", "chain", true, map[string]bool{"chain": true, "mid": true}, false},
		{"依赖不在目录", "orphan", true, all, false},
		{"模型不在目录", "unknown", true, all, false},
		{"被停用", "main", false, all, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := localModelCanRun(tc.id, tc.enabled, tc.installed, byID); got != tc.want {
				t.Fatalf("应得 %v，得到 %v", tc.want, got)
			}
		})
	}
}
