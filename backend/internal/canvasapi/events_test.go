package canvasapi

import (
	"testing"

	"lingdong-api/internal/model"
)

func TestValidateAgentWorkerEvent(t *testing.T) {
	task := &model.CanvasTask{
		ID:        "task-1",
		ProjectID: "p1",
		Kind:      model.CanvasTaskKindAgentRun,
		Params:    model.JSON(`{"runId":"run-1","sessionFile":"run-1.jsonl","input":{"sessionFile":"run-1.jsonl"}}`),
	}
	envelope := func(seq any, runID, file, eventType string) map[string]any {
		data := map[string]any{
			"runId":       runID,
			"sessionFile": file,
			"event":       map[string]any{"type": eventType},
		}
		if seq != nil {
			data["seq"] = seq
		}
		return data
	}

	if seq, has, err := validateAgentWorkerEvent(task, envelope(float64(1), "run-1", "run-1.jsonl", "text")); err != nil || !has || seq != 1 {
		t.Fatalf("合法事件应通过：seq=%v has=%v err=%v", seq, has, err)
	}
	// 旧 worker 无 seq 仍按 legacy 受理。
	if _, has, err := validateAgentWorkerEvent(task, envelope(nil, "run-1", "run-1.jsonl", "text")); err != nil || has {
		t.Fatalf("缺失 seq 应按 legacy 受理：has=%v err=%v", has, err)
	}
	// 非法结构/归属/seq 一律拒绝。
	cases := []struct {
		name string
		data any
	}{
		{"非对象", "x"},
		{"缺 runId", map[string]any{"runId": "", "sessionFile": "run-1.jsonl", "event": map[string]any{"type": "text"}}},
		{"缺 sessionFile", map[string]any{"runId": "run-1", "sessionFile": "", "event": map[string]any{"type": "text"}}},
		{"runId 不匹配", envelope(float64(1), "run-other", "run-1.jsonl", "text")},
		{"sessionFile 不匹配", envelope(float64(1), "run-1", "other.jsonl", "text")},
		{"event 非对象", map[string]any{"runId": "run-1", "sessionFile": "run-1.jsonl", "event": "x"}},
		{"event.type 为空", envelope(float64(1), "run-1", "run-1.jsonl", "")},
		{"seq=0", envelope(float64(0), "run-1", "run-1.jsonl", "text")},
		{"seq 非整数", envelope(1.5, "run-1", "run-1.jsonl", "text")},
		{"seq 为字符串", envelope("1", "run-1", "run-1.jsonl", "text")},
	}
	for _, tc := range cases {
		if _, _, err := validateAgentWorkerEvent(task, tc.data); err == nil {
			t.Fatalf("%s 应被拒绝", tc.name)
		}
	}
}

func TestAgentTaskSessionFileFallbackInput(t *testing.T) {
	task := &model.CanvasTask{Params: model.JSON(`{"runId":"run-1","input":{"sessionFile":"a.jsonl"}}`)}
	if got := taskSessionFile(task); got != "a.jsonl" {
		t.Fatalf("应回退 input.sessionFile，得到 %q", got)
	}
}