package canvasapi

import (
	"testing"

	"lingdong-api/internal/collab/docengine"
)

// TestDefaultCanvasRecordEncodesUserDoc 守新建项目默认画布：编码出的 userDoc 可回读且与客户端初始画布一致。
func TestDefaultCanvasRecordEncodesUserDoc(t *testing.T) {
	state, err := encodeCanvasDocState([]docengine.CanvasRecord{defaultCanvasRecord()})
	if err != nil {
		t.Fatalf("编码默认画布失败: %v", err)
	}
	if len(state) == 0 {
		t.Fatal("默认画布状态为空")
	}
	decoded, err := docengine.DecodeCanvases(state, nil)
	if err != nil {
		t.Fatalf("回读默认画布失败: %v", err)
	}
	if len(decoded) != 1 {
		t.Fatalf("期望 1 个默认画布，实际 %d", len(decoded))
	}
	canvas := decoded[0]
	if canvas.ID != "画布1.json" || canvas.Name != "画布1" {
		t.Fatalf("默认画布标识不符: %+v", canvas)
	}
	if canvas.Viewport != (docengine.CanvasViewport{X: 0, Y: 0, Zoom: 1}) {
		t.Fatalf("默认画布视口不符: %+v", canvas.Viewport)
	}
	if len(canvas.Nodes) != 0 || len(canvas.Edges) != 0 {
		t.Fatalf("默认画布节点/边应为空: nodes=%d edges=%d", len(canvas.Nodes), len(canvas.Edges))
	}
}
