package canvasapi

import (
	"strings"
	"testing"

	"lingdong-api/internal/model"
)

func TestValidateRunWorkerEnvelope(t *testing.T) {
	agentTask := &model.CanvasTask{
		Kind:   model.CanvasTaskKindAgentRun,
		Params: model.JSON(`{"runId":"run-1","sessionFile":"s1.jsonl"}`),
	}
	data := map[string]any{
		"runId": "run-1", "sessionFile": "s1.jsonl", "seq": float64(3),
		"event": map[string]any{"type": "text", "blockId": "b", "delta": "a"},
	}
	env, eventType, seq, hasSeq, err := validateRunWorkerEnvelope(agentTask, EventAgent, data)
	if err != nil || env == nil || eventType != "text" || !hasSeq || seq != 3 {
		t.Fatalf("valid agent envelope rejected: %v %v", eventType, err)
	}

	previzTask := &model.CanvasTask{
		Kind:   model.CanvasTaskKindPrevizRun,
		NodeID: "node-1",
		Params: model.JSON(`{"runId":"run-2"}`),
	}
	previzData := map[string]any{
		"runId": "run-2", "nodeId": "node-1",
		"event": map[string]any{"type": "text", "blockId": "b", "delta": "a"},
	}
	_, eventType, _, hasSeq, err = validateRunWorkerEnvelope(previzTask, "previz", previzData)
	if err != nil || eventType != "text" || hasSeq {
		t.Fatalf("legacy previz envelope rejected: %v", err)
	}

	previzData["nodeId"] = "node-x"
	if _, _, _, _, err := validateRunWorkerEnvelope(previzTask, "previz", previzData); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("cross-node previz envelope must be rejected, got %v", err)
	}
	if _, _, _, _, err := validateRunWorkerEnvelope(agentTask, "previz", data); err == nil {
		t.Fatalf("channel mismatch must be rejected")
	}
}

func TestRunStreamKindAndStatus(t *testing.T) {
	agent := &model.CanvasTask{Kind: model.CanvasTaskKindAgentRun, Status: model.CanvasTaskStatusRunning}
	if runStreamKindOf(agent) != runStreamKindAgent || runStreamChannelOf(runStreamKindAgent) != EventAgent ||
		runStreamKindLabel(runStreamKindAgent) != "canvas-agent" || runStreamStatusOf(agent) != "running" {
		t.Fatalf("agent run stream mapping wrong")
	}
	previz := &model.CanvasTask{Kind: model.CanvasTaskKindPrevizRun, Status: model.CanvasTaskStatusCanceled}
	if runStreamKindOf(previz) != runStreamKindPreviz || runStreamChannelOf(runStreamKindPreviz) != "previz" ||
		runStreamKindLabel(runStreamKindPreviz) != "previz-agent" || runStreamStatusOf(previz) != "canceled" {
		t.Fatalf("previz run stream mapping wrong")
	}
	if runStreamStatusOf(nil) != "missing" {
		t.Fatalf("nil task should map missing")
	}
}

func TestRunStreamTerminalTypes(t *testing.T) {
	if !isRunStreamTerminalType("done") || !isRunStreamTerminalType("error") || isRunStreamTerminalType("text") {
		t.Fatalf("terminal type detection wrong")
	}
}
