package docengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/reearth/ygo/crdt"
)

// 画布文档记录是 userDoc.canvases 下单个画布的类型化视图；
// 与 packages/collab-client/src/userdoc.ts 的 CanvasSnapshot 同构，供导出物化与包导入使用。

// CanvasViewport 是画布视口。
type CanvasViewport struct {
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Zoom float64 `json:"zoom"`
}

// CanvasPoint 是节点坐标。
type CanvasPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// CanvasGeometry 是节点尺寸。
type CanvasGeometry struct {
	Width  *float64 `json:"width,omitempty"`
	Height *float64 `json:"height,omitempty"`
}

// CanvasNodeRecord 是单个节点的 Y.Doc 记录（props 为业务数据，正文在 Text）。
type CanvasNodeRecord struct {
	ID       string
	Type     *string
	Position *CanvasPoint
	ParentID *string
	OrderKey float64
	ZIndex   *float64
	Geometry *CanvasGeometry
	Label    *string
	Props    map[string]any
	// Text 为 nil 表示节点没有 Y.Text；非 nil 时即使为空串也对应一个 Y.Text。
	Text *string
}

// CanvasEdgeRecord 是单条边的 Y.Doc 记录。
type CanvasEdgeRecord struct {
	ID           string
	Source       string
	Target       string
	SourceHandle *string
	TargetHandle *string
	Type         *string
	Label        *string
	OrderKey     float64
	Data         map[string]any
}

// CanvasRecord 是单个画布的 Y.Doc 记录。
type CanvasRecord struct {
	ID       string
	Name     string
	OrderKey float64
	Viewport CanvasViewport
	Nodes    []CanvasNodeRecord
	Edges    []CanvasEdgeRecord
}

// canvasDecodeMaxUpdateBytes 给导出物化留足单帧/快照空间，避免大画布被默认 512KB 限制拒绝。
const canvasDecodeMaxUpdateBytes = 64 << 20

// decodeRaw 是 Y.Doc JSON 投影的反序列化结构（字段缺失区分于零值用指针）。
type decodeRawCanvas struct {
	Name     string                   `json:"name"`
	OrderKey *float64                 `json:"orderKey"`
	Viewport *CanvasViewport          `json:"viewport"`
	Nodes    map[string]decodeRawNode `json:"nodes"`
	Edges    map[string]decodeRawEdge `json:"edges"`
}

type decodeRawNode struct {
	Type     *string         `json:"type"`
	Position *CanvasPoint    `json:"position"`
	ParentID *string         `json:"parentId"`
	OrderKey *float64        `json:"orderKey"`
	ZIndex   *float64        `json:"zIndex"`
	Geometry *CanvasGeometry `json:"geometry"`
	Label    *string         `json:"label"`
	Props    map[string]any  `json:"props"`
	Text     *string         `json:"text"`
}

type decodeRawEdge struct {
	Source       *string        `json:"source"`
	Target       *string        `json:"target"`
	SourceHandle *string        `json:"sourceHandle"`
	TargetHandle *string        `json:"targetHandle"`
	Type         *string        `json:"type"`
	Label        *string        `json:"label"`
	OrderKey     *float64       `json:"orderKey"`
	Data         map[string]any `json:"data"`
}

// DecodeCanvases 从 userDoc 快照+增量中读取全部画布记录（按 orderKey 与 id 排序）。
// 没有文档或 canvases 为空时返回空切片；文档损坏返回错误。
func DecodeCanvases(snapshot []byte, updates [][]byte) ([]CanvasRecord, error) {
	if len(snapshot) == 0 && len(updates) == 0 {
		return nil, nil
	}
	engine := NewYgoEngine(canvasDecodeMaxUpdateBytes)
	defer engine.Destroy()
	if err := engine.Load(snapshot, updates); err != nil {
		return nil, fmt.Errorf("画布文档解码失败: %w", err)
	}
	raw, err := engine.MapJSON("canvases")
	if err != nil {
		return nil, fmt.Errorf("画布文档投影失败: %w", err)
	}
	var byID map[string]json.RawMessage
	if err := json.Unmarshal(raw, &byID); err != nil {
		return nil, fmt.Errorf("画布文档投影不是合法 JSON: %w", err)
	}
	if len(byID) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]CanvasRecord, 0, len(ids))
	for _, id := range ids {
		var rawCanvas decodeRawCanvas
		if err := json.Unmarshal(byID[id], &rawCanvas); err != nil {
			return nil, fmt.Errorf("画布 %q 结构无效: %w", id, err)
		}
		out = append(out, canvasRecordFromRaw(id, rawCanvas))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].OrderKey != out[j].OrderKey {
			return out[i].OrderKey < out[j].OrderKey
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func canvasRecordFromRaw(id string, raw decodeRawCanvas) CanvasRecord {
	record := CanvasRecord{
		ID:       id,
		Name:     raw.Name,
		Viewport: normalizeCanvasViewport(raw.Viewport),
	}
	if raw.OrderKey != nil {
		record.OrderKey = *raw.OrderKey
	}
	nodes := make([]CanvasNodeRecord, 0, len(raw.Nodes))
	for nodeID, item := range raw.Nodes {
		node := CanvasNodeRecord{
			ID:       nodeID,
			Type:     item.Type,
			Position: item.Position,
			ParentID: item.ParentID,
			ZIndex:   item.ZIndex,
			Geometry: item.Geometry,
			Label:    item.Label,
			Props:    item.Props,
			Text:     item.Text,
		}
		if item.OrderKey != nil {
			node.OrderKey = *item.OrderKey
		}
		nodes = append(nodes, node)
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].OrderKey != nodes[j].OrderKey {
			return nodes[i].OrderKey < nodes[j].OrderKey
		}
		return nodes[i].ID < nodes[j].ID
	})
	record.Nodes = nodes
	edges := make([]CanvasEdgeRecord, 0, len(raw.Edges))
	for edgeID, item := range raw.Edges {
		if item.Source == nil || item.Target == nil {
			continue
		}
		edge := CanvasEdgeRecord{
			ID:           edgeID,
			Source:       *item.Source,
			Target:       *item.Target,
			SourceHandle: item.SourceHandle,
			TargetHandle: item.TargetHandle,
			Type:         item.Type,
			Label:        item.Label,
			Data:         item.Data,
		}
		if item.OrderKey != nil {
			edge.OrderKey = *item.OrderKey
		}
		edges = append(edges, edge)
	}
	sort.SliceStable(edges, func(i, j int) bool {
		if edges[i].OrderKey != edges[j].OrderKey {
			return edges[i].OrderKey < edges[j].OrderKey
		}
		return edges[i].ID < edges[j].ID
	})
	record.Edges = edges
	return record
}

func normalizeCanvasViewport(raw *CanvasViewport) CanvasViewport {
	if raw == nil {
		return CanvasViewport{Zoom: 1}
	}
	out := *raw
	if out.Zoom <= 0 {
		out.Zoom = 1
	}
	return out
}

// EncodeUserDocState 把画布记录编码为完整的 userDoc Yjs V1 状态（含 meta.schemaVersion=2）。
// 生成的状态可直接作为 doc_snapshots.state，由客户端 yjs 直接加载。
func EncodeUserDocState(canvases []CanvasRecord) ([]byte, error) {
	doc := crdt.New()
	if doc == nil {
		return nil, errors.New("创建协作文档失败")
	}
	defer doc.Destroy()
	meta := doc.GetMap("meta")
	root := doc.GetMap("canvases")

	sorted := append([]CanvasRecord(nil), canvases...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	seen := make(map[string]bool, len(sorted))

	doc.Transact(func(txn *crdt.Transaction) {
		meta.Set(txn, "schemaVersion", 2)
		for _, canvas := range sorted {
			id := strings.TrimSpace(canvas.ID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			root.Set(txn, id, buildCanvasMap(txn, canvas))
		}
	})
	state := crdt.EncodeStateAsUpdateV1(doc, nil)
	if len(state) == 0 {
		return nil, errors.New("协作文档编码为空")
	}
	return append([]byte(nil), state...), nil
}

func buildCanvasMap(txn *crdt.Transaction, canvas CanvasRecord) *crdt.YMap {
	cm := crdt.NewMapPrelim()
	name := canvas.Name
	if name == "" {
		name = basenameOfCanvasID(canvas.ID)
	}
	cm.Set(txn, "name", name)
	cm.Set(txn, "orderKey", canvas.OrderKey)
	viewport := normalizeCanvasViewport(&canvas.Viewport)
	cm.Set(txn, "viewport", map[string]any{"x": viewport.X, "y": viewport.Y, "zoom": viewport.Zoom})

	nodes := crdt.NewMapPrelim()
	for _, node := range canvas.Nodes {
		if strings.TrimSpace(node.ID) == "" {
			continue
		}
		nodes.Set(txn, node.ID, buildNodeMap(txn, node))
	}
	cm.Set(txn, "nodes", nodes)

	edges := crdt.NewMapPrelim()
	for _, edge := range canvas.Edges {
		if strings.TrimSpace(edge.ID) == "" {
			continue
		}
		edges.Set(txn, edge.ID, buildEdgeMap(txn, edge))
	}
	cm.Set(txn, "edges", edges)
	return cm
}

func buildNodeMap(txn *crdt.Transaction, node CanvasNodeRecord) *crdt.YMap {
	nm := crdt.NewMapPrelim()
	nm.Set(txn, "id", node.ID)
	if node.Type != nil {
		nm.Set(txn, "type", *node.Type)
	}
	if node.Position != nil {
		nm.Set(txn, "position", map[string]any{"x": node.Position.X, "y": node.Position.Y})
	}
	if node.ParentID != nil {
		nm.Set(txn, "parentId", *node.ParentID)
	}
	nm.Set(txn, "orderKey", node.OrderKey)
	if node.ZIndex != nil {
		nm.Set(txn, "zIndex", *node.ZIndex)
	}
	if node.Geometry != nil && (node.Geometry.Width != nil || node.Geometry.Height != nil) {
		geometry := map[string]any{}
		if node.Geometry.Width != nil {
			geometry["width"] = *node.Geometry.Width
		}
		if node.Geometry.Height != nil {
			geometry["height"] = *node.Geometry.Height
		}
		nm.Set(txn, "geometry", geometry)
	}
	if node.Label != nil {
		nm.Set(txn, "label", *node.Label)
	}
	if node.Props != nil {
		props := crdt.NewMapPrelim()
		for key, value := range node.Props {
			if value == nil {
				continue
			}
			props.Set(txn, key, value)
		}
		nm.Set(txn, "props", props)
	}
	if node.Text != nil {
		text := crdt.NewTextPrelim()
		if *node.Text != "" {
			text.Insert(txn, 0, *node.Text, nil)
		}
		nm.Set(txn, "text", text)
	}
	return nm
}

func buildEdgeMap(txn *crdt.Transaction, edge CanvasEdgeRecord) *crdt.YMap {
	em := crdt.NewMapPrelim()
	em.Set(txn, "id", edge.ID)
	em.Set(txn, "source", edge.Source)
	em.Set(txn, "target", edge.Target)
	if edge.SourceHandle != nil {
		em.Set(txn, "sourceHandle", *edge.SourceHandle)
	}
	if edge.TargetHandle != nil {
		em.Set(txn, "targetHandle", *edge.TargetHandle)
	}
	if edge.Type != nil {
		em.Set(txn, "type", *edge.Type)
	}
	if edge.Label != nil {
		em.Set(txn, "label", *edge.Label)
	}
	em.Set(txn, "orderKey", edge.OrderKey)
	if edge.Data != nil {
		data := map[string]any{}
		for key, value := range edge.Data {
			if value == nil {
				continue
			}
			data[key] = value
		}
		em.Set(txn, "data", data)
	}
	return em
}

func basenameOfCanvasID(id string) string {
	clean := strings.ReplaceAll(id, "\\", "/")
	if index := strings.LastIndex(clean, "/"); index >= 0 {
		clean = clean[index+1:]
	}
	clean = strings.TrimSuffix(clean, ".json")
	if clean == "" {
		return id
	}
	return clean
}
