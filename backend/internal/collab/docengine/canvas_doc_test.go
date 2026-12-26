package docengine

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type canvasFixture struct {
	Encoding string `json:"encoding"`
	State    string `json:"state"`
}

func loadCanvasFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "canvas_doc_fixture.json"))
	if err != nil {
		t.Fatalf("读取画布夹具失败: %v", err)
	}
	var fx canvasFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("解析画布夹具失败: %v", err)
	}
	if fx.Encoding != "yjs-v1" || fx.State == "" {
		t.Fatalf("画布夹具格式无效: %+v", fx)
	}
	state, err := base64.StdEncoding.DecodeString(fx.State)
	if err != nil {
		t.Fatalf("画布夹具 base64 非法: %v", err)
	}
	return state
}

func strPtr(value string) *string { return &value }

func floatPtr(value float64) *float64 { return &value }

// TestDecodeCanvasesFromJSFixture 断言 Go 侧能按 JS yjs 写出的 userDoc 结构读取画布/节点/正文/边。
func TestDecodeCanvasesFromJSFixture(t *testing.T) {
	canvases, err := DecodeCanvases(loadCanvasFixture(t), nil)
	if err != nil {
		t.Fatalf("解码画布夹具失败: %v", err)
	}
	if len(canvases) != 1 {
		t.Fatalf("期望 1 个画布，实际 %d", len(canvases))
	}
	canvas := canvases[0]
	if canvas.ID != "画布1.json" || canvas.Name != "画布1" || canvas.OrderKey != 0 {
		t.Fatalf("画布元信息不符: %+v", canvas)
	}
	if canvas.Viewport != (CanvasViewport{X: 1.5, Y: -2, Zoom: 0.75}) {
		t.Fatalf("视口不符: %+v", canvas.Viewport)
	}
	if len(canvas.Nodes) != 1 || len(canvas.Edges) != 1 {
		t.Fatalf("节点/边数量不符: nodes=%d edges=%d", len(canvas.Nodes), len(canvas.Edges))
	}
	node := canvas.Nodes[0]
	if node.ID != "node-1" || node.Type == nil || *node.Type != "remote-textNode" || node.Label == nil || *node.Label != "剧本" {
		t.Fatalf("节点字段不符: %+v", node)
	}
	if node.Position == nil || *node.Position != (CanvasPoint{X: 10, Y: 20}) {
		t.Fatalf("节点位置不符: %+v", node.Position)
	}
	if node.Text == nil || *node.Text != "第一行\n<台词>你好</台词>" {
		t.Fatalf("节点正文不符: %v", node.Text)
	}
	if node.Props == nil || node.Props["prompt"] != "写一段旁白" {
		t.Fatalf("节点 props 不符: %+v", node.Props)
	}
	handles, ok := node.Props["handles"].([]any)
	if !ok || len(handles) != 1 {
		t.Fatalf("节点 props 数组不符: %+v", node.Props["handles"])
	}
	edge := canvas.Edges[0]
	if edge.ID != "edge-1" || edge.Source != "node-1" || edge.Target != "node-2" {
		t.Fatalf("边字段不符: %+v", edge)
	}
	if edge.Data == nil || edge.Data["k"] != "v" {
		t.Fatalf("边 data 不符: %+v", edge.Data)
	}
	if edge.SourceHandle == nil || *edge.SourceHandle != "text" || edge.TargetHandle == nil || *edge.TargetHandle != "in" {
		t.Fatalf("边端口不符: %+v", edge)
	}
}

// TestEncodeUserDocStateRoundTrip 断言 Go 侧编码出的 userDoc 可被自身解码且字段完整。
func TestEncodeUserDocStateRoundTrip(t *testing.T) {
	canvases := []CanvasRecord{
		{
			ID:       "folder/分镜.json",
			Name:     "分镜",
			OrderKey: 2,
			Viewport: CanvasViewport{X: 3, Y: 4, Zoom: 1.25},
			Nodes: []CanvasNodeRecord{
				{
					ID:       "n1",
					Type:     strPtr("remote-textNode"),
					Position: &CanvasPoint{X: 1, Y: 2},
					OrderKey: 0,
					Geometry: &CanvasGeometry{Width: floatPtr(120), Height: floatPtr(60)},
					Label:    strPtr("文本"),
					Props:    map[string]any{"prompt": "正文", "handles": []any{map[string]any{"id": "in"}}},
					Text:     strPtr("剧本正文\n第二行"),
				},
				{
					ID:       "n2",
					Type:     strPtr("remote-videoNode"),
					OrderKey: 1,
					Props:    map[string]any{"outputs": map[string]any{}},
					Text:     strPtr(""),
				},
			},
			Edges: []CanvasEdgeRecord{
				{
					ID: "e1", Source: "n1", Target: "n2", OrderKey: 0,
					SourceHandle: strPtr("text"), TargetHandle: strPtr("in"), Type: strPtr("simplebezier"),
					Data: map[string]any{"k": "v"},
				},
			},
		},
	}
	state, err := EncodeUserDocState(canvases)
	if err != nil {
		t.Fatalf("编码 userDoc 失败: %v", err)
	}
	engine := NewYgoEngine(0)
	defer engine.Destroy()
	if err := engine.Load(state, nil); err != nil {
		t.Fatalf("生成状态无法加载: %v", err)
	}
	metaRaw, err := engine.MapJSON("meta")
	if err != nil {
		t.Fatalf("读取 meta 失败: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metaRaw, &meta); err != nil || meta["schemaVersion"] != float64(2) {
		t.Fatalf("meta.schemaVersion 应为 2: %s err=%v", string(metaRaw), err)
	}

	decoded, err := DecodeCanvases(state, nil)
	if err != nil {
		t.Fatalf("回读 userDoc 失败: %v", err)
	}
	if len(decoded) != 1 {
		t.Fatalf("期望 1 个画布，实际 %d", len(decoded))
	}
	got := decoded[0]
	if got.ID != canvases[0].ID || got.Name != "分镜" || got.OrderKey != 2 || got.Viewport != canvases[0].Viewport {
		t.Fatalf("画布回读不符: %+v", got)
	}
	if len(got.Nodes) != 2 || len(got.Edges) != 1 {
		t.Fatalf("节点/边数量不符: %+v", got)
	}
	if got.Nodes[0].Text == nil || *got.Nodes[0].Text != "剧本正文\n第二行" {
		t.Fatalf("文本节点正文回读不符: %v", got.Nodes[0].Text)
	}
	if got.Nodes[1].Text == nil || *got.Nodes[1].Text != "" {
		t.Fatalf("空正文节点应保留 Y.Text 标记: %v", got.Nodes[1].Text)
	}
	if got.Nodes[0].Geometry == nil || got.Nodes[0].Geometry.Width == nil || *got.Nodes[0].Geometry.Width != 120 || *got.Nodes[0].Geometry.Height != 60 {
		t.Fatalf("尺寸回读不符: %+v", got.Nodes[0].Geometry)
	}
	if got.Edges[0].Data == nil || !reflect.DeepEqual(got.Edges[0].Data, map[string]any{"k": "v"}) {
		t.Fatalf("边 data 回读不符: %+v", got.Edges[0].Data)
	}
}

// TestDecodeCanvasesEmpty 断言没有文档时返回空结果不报错。
func TestDecodeCanvasesEmpty(t *testing.T) {
	got, err := DecodeCanvases(nil, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("空文档应返回空画布列表: %v err=%v", got, err)
	}
}
