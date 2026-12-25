package relay

import (
	"errors"
	"testing"
)

func TestApplyReasoningInjectionUsesStrippedBodyOnError(t *testing.T) {
	prev := reasoningInjector
	defer func() { reasoningInjector = prev }()
	reasoningInjector = func(modelID string, body []byte, preserveClient bool) ([]byte, error) {
		if modelID != "m" || preserveClient {
			t.Fatalf("参数传递不符: model=%q preserve=%v", modelID, preserveClient)
		}
		return []byte(`{"stripped":true}`), errors.New("db down")
	}
	got := applyReasoningInjection("m", []byte(`{"raw":true}`), false)
	if string(got) != `{"stripped":true}` {
		t.Fatalf("错误时应使用已剥离平台参数的报文，实际 %s", got)
	}
}

func TestApplyReasoningInjectionForwardsPreserveFlag(t *testing.T) {
	prev := reasoningInjector
	defer func() { reasoningInjector = prev }()
	reasoningInjector = func(modelID string, body []byte, preserveClient bool) ([]byte, error) {
		if !preserveClient {
			t.Fatal("原生入站应传递 preserveClient=true")
		}
		return body, nil
	}
	got := applyReasoningInjection("m", []byte(`{"native":true}`), true)
	if string(got) != `{"native":true}` {
		t.Fatalf("应原样返回，实际 %s", got)
	}
}
