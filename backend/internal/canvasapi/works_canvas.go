package canvasapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime"
	"path"
	"sort"
	"strings"

	worksvc "lingdong-api/apps/default/service"
	"lingdong-api/internal/collab/docengine"
	"lingdong-api/internal/collab/realtime"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
)

// 云画布项目的内容真相是 Y.Doc，工作区只存素材与 project.json；
// 作品分享打包/导入时在边界完成 Y.Doc 画布 → 标准画布 JSON（+正文文件）的物化与反向种子。
const (
	workCanvasDocumentMaxBytes = 32 << 20
	workCanvasTextMaxBytes     = 32 << 20
)

// isCanvasDocumentWorkspacePath 判断工作区相对路径是否可能是画布文档（与客户端 isCanvasJsonPath 对齐）。
func isCanvasDocumentWorkspacePath(p string) bool {
	clean, ok := normalizeWorkPackagePath(p)
	if !ok || isExcludedWorkspaceRelPath(clean) {
		return false
	}
	lower := strings.ToLower(clean)
	if lower == "project.json" || !strings.HasSuffix(lower, ".json") {
		return false
	}
	for _, prefix := range []string{"assets/", ".agent/", ".preview/"} {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	return true
}

func canvasNodeTextPath(nodeID string) (string, bool) {
	if strings.TrimSpace(nodeID) == "" {
		return "", false
	}
	clean, ok := normalizeWorkPackagePath("assets/" + nodeID + "/content.md")
	if !ok || isExcludedWorkspaceRelPath(clean) {
		return "", false
	}
	return clean, true
}

// canvasV1Parsed 是标准画布 JSON（V1：lingdongCanvas + nodes/edges/viewport，兼容旧 nodes/edges）的解析结果。
type canvasV1Parsed struct {
	Nodes    []map[string]any
	Edges    []map[string]any
	Viewport docengine.CanvasViewport
}

func asJSONNumber(value any) (float64, bool) {
	switch current := value.(type) {
	case float64:
		return current, !math.IsNaN(current) && !math.IsInf(current, 0)
	case float32:
		v := float64(current)
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	case int:
		return float64(current), true
	case int64:
		return float64(current), true
	case json.Number:
		v, err := current.Float64()
		return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
	default:
		return 0, false
	}
}

func parseCanvasViewportValue(raw any) docengine.CanvasViewport {
	viewport := docengine.CanvasViewport{Zoom: 1}
	obj, ok := raw.(map[string]any)
	if !ok {
		return viewport
	}
	if value, ok := asJSONNumber(obj["x"]); ok {
		viewport.X = value
	}
	if value, ok := asJSONNumber(obj["y"]); ok {
		viewport.Y = value
	}
	if value, ok := asJSONNumber(obj["zoom"]); ok && value > 0 {
		viewport.Zoom = value
	}
	return viewport
}

// parseCanvasV1Bytes 解析标准画布 JSON；非画布文档返回 false。
func parseCanvasV1Bytes(raw []byte) (*canvasV1Parsed, bool) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return nil, false
	}
	if marker, exists := root["lingdongCanvas"]; exists {
		flag, ok := marker.(bool)
		if !ok || !flag {
			return nil, false
		}
	}
	nodesAny, ok := root["nodes"].([]any)
	if !ok {
		return nil, false
	}
	edgesAny, hasEdges := root["edges"].([]any)
	_, hasMarker := root["lingdongCanvas"]
	if !hasMarker && !hasEdges {
		return nil, false
	}
	parsed := &canvasV1Parsed{
		Nodes:    make([]map[string]any, 0, len(nodesAny)),
		Edges:    make([]map[string]any, 0, len(edgesAny)),
		Viewport: parseCanvasViewportValue(root["viewport"]),
	}
	for _, item := range nodesAny {
		if node, ok := item.(map[string]any); ok {
			parsed.Nodes = append(parsed.Nodes, node)
		}
	}
	for _, item := range edgesAny {
		if edge, ok := item.(map[string]any); ok {
			parsed.Edges = append(parsed.Edges, edge)
		}
	}
	return parsed, true
}

var canvasNodeRuntimeKeys = map[string]bool{
	"outputs": true, "mediaTask": true, "textPath": true, "text": true,
	"selected": true, "dragging": true, "resizing": true, "computedPosition": true,
	"handleBounds": true, "dimensions": true, "events": true, "initialized": true,
	"positionAbsolute": true, "isParent": true, "parentId": true,
}

var canvasEdgeKnownKeys = map[string]bool{
	"id": true, "source": true, "target": true,
	"sourceHandle": true, "targetHandle": true, "type": true, "label": true,
}

var canvasEdgeRuntimeKeys = map[string]bool{
	"selected": true, "sourceNode": true, "targetNode": true,
	"sourceX": true, "sourceY": true, "targetX": true, "targetY": true, "events": true,
}

// canvasRecordFromV1 把标准画布 JSON 转为 Y.Doc 记录（与桌面 canvasDocument.ts 的 v1ToCanvasSnapshot 同口径）。
func canvasRecordFromV1(
	id string,
	parsed *canvasV1Parsed,
	readText func(path string) (string, bool),
) docengine.CanvasRecord {
	record := docengine.CanvasRecord{
		ID:       id,
		Name:     canvasNameFromPath(id),
		Viewport: parsed.Viewport,
		Nodes:    make([]docengine.CanvasNodeRecord, 0, len(parsed.Nodes)),
		Edges:    make([]docengine.CanvasEdgeRecord, 0, len(parsed.Edges)),
	}
	for index, rawNode := range parsed.Nodes {
		nodeID, ok := rawNode["id"].(string)
		if !ok || nodeID == "" {
			continue
		}
		node := docengine.CanvasNodeRecord{ID: nodeID, OrderKey: float64(index)}
		if value, ok := rawNode["type"].(string); ok && value != "" {
			node.Type = &value
		}
		if position, ok := rawNode["position"].(map[string]any); ok {
			x, okX := asJSONNumber(position["x"])
			y, okY := asJSONNumber(position["y"])
			if okX && okY {
				node.Position = &docengine.CanvasPoint{X: x, Y: y}
			}
		}
		if value, ok := rawNode["parentNode"].(string); ok && value != "" {
			node.ParentID = &value
		}
		if zIndex, ok := asJSONNumber(rawNode["zIndex"]); ok {
			node.ZIndex = &zIndex
		}
		var width, height *float64
		if value, ok := asJSONNumber(rawNode["width"]); ok {
			width = &value
		}
		if value, ok := asJSONNumber(rawNode["height"]); ok {
			height = &value
		}
		if width != nil || height != nil {
			node.Geometry = &docengine.CanvasGeometry{Width: width, Height: height}
		}
		data, _ := rawNode["data"].(map[string]any)
		if label, ok := data["label"].(string); ok {
			node.Label = &label
		}
		props := map[string]any{}
		for key, value := range data {
			if key == "label" || canvasNodeRuntimeKeys[key] {
				continue
			}
			props[key] = cloneCanvasJSONValue(value)
		}
		if outputs, exists := data["outputs"]; exists {
			props["outputs"] = cloneCanvasJSONValue(outputs)
		}
		if len(props) > 0 {
			node.Props = props
		}
		if textPath, ok := data["textPath"].(string); ok && strings.TrimSpace(textPath) != "" {
			text := ""
			if clean, valid := normalizeWorkPackagePath(textPath); valid && readText != nil {
				if content, found := readText(clean); found {
					text = content
				}
			}
			node.Text = &text
		} else if inline, ok := data["text"].(string); ok {
			node.Text = &inline
		}
		record.Nodes = append(record.Nodes, node)
	}
	for index, rawEdge := range parsed.Edges {
		edgeID, ok := rawEdge["id"].(string)
		if !ok || edgeID == "" {
			continue
		}
		source, okSource := rawEdge["source"].(string)
		target, okTarget := rawEdge["target"].(string)
		if !okSource || !okTarget {
			continue
		}
		edge := docengine.CanvasEdgeRecord{ID: edgeID, Source: source, Target: target, OrderKey: float64(index)}
		if value, ok := rawEdge["sourceHandle"].(string); ok && value != "" {
			edge.SourceHandle = &value
		}
		if value, ok := rawEdge["targetHandle"].(string); ok && value != "" {
			edge.TargetHandle = &value
		}
		if value, ok := rawEdge["type"].(string); ok && value != "" {
			edge.Type = &value
		}
		if value, ok := rawEdge["label"].(string); ok && value != "" {
			edge.Label = &value
		}
		if rawData, ok := rawEdge["data"].(map[string]any); ok {
			edge.Data = cloneCanvasJSONMap(rawData)
		} else {
			extras := map[string]any{}
			for key, value := range rawEdge {
				if canvasEdgeKnownKeys[key] || canvasEdgeRuntimeKeys[key] {
					continue
				}
				extras[key] = cloneCanvasJSONValue(value)
			}
			if len(extras) > 0 {
				edge.Data = extras
			}
		}
		record.Edges = append(record.Edges, edge)
	}
	return record
}

func canvasNameFromPath(p string) string {
	base := path.Base(strings.ReplaceAll(p, "\\", "/"))
	return strings.TrimSuffix(base, path.Ext(base))
}

func cloneCanvasJSONValue(value any) any {
	switch current := value.(type) {
	case map[string]any:
		return cloneCanvasJSONMap(current)
	case []any:
		out := make([]any, len(current))
		for i, item := range current {
			out[i] = cloneCanvasJSONValue(item)
		}
		return out
	default:
		return current
	}
}

func cloneCanvasJSONMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = cloneCanvasJSONValue(value)
	}
	return out
}

// workCanvasImportResult 是导入前的画布文档预处理结果。
type workCanvasImportResult struct {
	remaining   []workImportEntry
	docState    []byte
	canvasCount int
	totalBytes  int64
}

// prepareImportedCanvasDocs 从项目包条目提取画布 JSON 与节点正文：
// 画布文档与对应 content.md 不写入云端工作区，而是编码为项目初始 Y.Doc 快照。
func prepareImportedCanvasDocs(entries []workImportEntry) (*workCanvasImportResult, error) {
	byPath := make(map[string]*workImportEntry, len(entries))
	for i := range entries {
		byPath[entries[i].path] = &entries[i]
	}
	consumed := map[string]bool{}
	textCache := map[string]string{}
	var records []docengine.CanvasRecord
	for i := range entries {
		entry := &entries[i]
		if !isCanvasDocumentWorkspacePath(entry.path) {
			continue
		}
		if entry.size > workCanvasDocumentMaxBytes {
			// 超大的根 JSON 不足以判定为画布文档，保持原有工作区文件处理。
			continue
		}
		raw, err := readZipEntryLimited(entry.file, workCanvasDocumentMaxBytes)
		if err != nil {
			return nil, err
		}
		parsed, ok := parseCanvasV1Bytes(raw)
		if !ok {
			continue
		}
		var textErr error
		record := canvasRecordFromV1(entry.path, parsed, func(textPath string) (string, bool) {
			if textErr != nil {
				return "", false
			}
			target, exists := byPath[textPath]
			if !exists {
				return "", false
			}
			if cached, ok := textCache[textPath]; ok {
				consumed[textPath] = true
				return cached, true
			}
			content, readErr := readZipEntryLimited(target.file, workCanvasTextMaxBytes)
			if readErr != nil {
				textErr = readErr
				return "", false
			}
			consumed[textPath] = true
			textCache[textPath] = string(content)
			return textCache[textPath], true
		})
		if textErr != nil {
			return nil, textErr
		}
		consumed[entry.path] = true
		records = append(records, record)
	}
	result := &workCanvasImportResult{canvasCount: len(records)}
	if len(records) > 0 {
		state, err := encodeCanvasDocState(records)
		if err != nil {
			return nil, err
		}
		result.docState = state
	}
	for i := range entries {
		entry := entries[i]
		if consumed[entry.path] {
			continue
		}
		result.remaining = append(result.remaining, entry)
		result.totalBytes += entry.size
	}
	return result, nil
}

// encodeCanvasDocState 把画布记录序列化为初始 userDoc 状态（按 id 排序并写入 orderKey）。
func encodeCanvasDocState(records []docengine.CanvasRecord) ([]byte, error) {
	if len(records) == 0 {
		return nil, nil
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	for i := range records {
		records[i].OrderKey = float64(i)
	}
	state, err := docengine.EncodeUserDocState(records)
	if err != nil {
		return nil, errs.Internal.WithMessage("画布文档编码失败")
	}
	return state, nil
}

func readZipEntryLimited(file *zip.File, limit int64) ([]byte, error) {
	rc, err := file.Open()
	if err != nil {
		return nil, workImportInvalid("项目包条目读取失败")
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, workImportInvalid("项目包条目损坏")
	}
	if int64(len(raw)) > limit {
		return nil, workImportInvalid("项目包条目超过大小上限")
	}
	return raw, nil
}

// ---- 云端项目打包：Y.Doc → 标准画布 JSON + 正文文件 ----

type workProjectedOutput struct {
	DataType     string
	Path         string
	Mime         string
	Version      int64
	AppliedAt    string
	SourceTaskID string
}

func canvasPortDataType(port string) string {
	switch port {
	case "image":
		return "IMAGE"
	case "video":
		return "VIDEO"
	case "audio":
		return "AUDIO"
	default:
		return ""
	}
}

func loadProjectCanvasRecords(ctx context.Context, projectID string) ([]docengine.CanvasRecord, error) {
	store := realtime.NewPGRoomStore(db.DB)
	snapshot, _, updates, err := store.Load(projectID)
	if err != nil {
		return nil, err
	}
	if len(snapshot) == 0 && len(updates) == 0 {
		return nil, nil
	}
	rawUpdates := make([][]byte, 0, len(updates))
	for _, item := range updates {
		rawUpdates = append(rawUpdates, item.Update)
	}
	return docengine.DecodeCanvases(snapshot, rawUpdates)
}

func loadProjectOutputsByNode(ctx context.Context, projectID string) (map[string]map[string]workProjectedOutput, error) {
	rows, err := blobService().ListOutputs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	grouped := make(map[string]map[string]workProjectedOutput)
	for _, row := range rows {
		if row.Path == "" || row.NodeID == "" || row.Port == "" {
			continue
		}
		dataType := canvasPortDataType(row.Port)
		if dataType == "" {
			continue
		}
		mimeType := row.Mime
		if mimeType == "" {
			mimeType = mime.TypeByExtension(path.Ext(row.Path))
			if mimeType == "" {
				mimeType = "application/octet-stream"
			}
		}
		if grouped[row.NodeID] == nil {
			grouped[row.NodeID] = map[string]workProjectedOutput{}
		}
		grouped[row.NodeID][row.Port] = workProjectedOutput{
			DataType:     dataType,
			Path:         row.Path,
			Mime:         mimeType,
			Version:      row.Version,
			AppliedAt:    row.AppliedAt,
			SourceTaskID: row.SourceTaskID,
		}
	}
	return grouped, nil
}

// mergeCanvasProjectedOutputs 与桌面 mergeProjectedOutputsIntoData 同口径合并节点输出投影。
func mergeCanvasProjectedOutputs(data map[string]any, projected map[string]workProjectedOutput) map[string]any {
	if len(projected) == 0 {
		return data
	}
	existingOutputs := map[string]any{}
	if current, ok := data["outputs"].(map[string]any); ok {
		for key, value := range current {
			existingOutputs[key] = value
		}
	}
	existingMeta := map[string]any{}
	if current, ok := data["outputsMeta"].(map[string]any); ok {
		for key, value := range current {
			existingMeta[key] = value
		}
	}
	ports := make([]string, 0, len(projected))
	for port := range projected {
		ports = append(ports, port)
	}
	sort.Strings(ports)
	for _, port := range ports {
		item := projected[port]
		value := map[string]any{"url": item.Path, "mimeType": item.Mime}
		meta, hasMeta := existingMeta[port].(map[string]any)
		appliedVersion := 0.0
		if hasMeta {
			if value, ok := asJSONNumber(meta["projectionVersion"]); ok {
				appliedVersion = value
			}
		}
		current, hasCurrent := existingOutputs[port]
		currentURL := ""
		if currentMap, ok := current.(map[string]any); ok {
			if valueMap, ok := currentMap["value"].(map[string]any); ok {
				currentURL, _ = valueMap["url"].(string)
			}
		}
		if hasMeta && appliedVersion >= float64(item.Version) {
			if !hasCurrent || currentURL == item.Path {
				existingOutputs[port] = map[string]any{"dataType": item.DataType, "value": value}
			}
			continue
		}
		existingOutputs[port] = map[string]any{"dataType": item.DataType, "value": value}
		metaOut := map[string]any{"projectionVersion": item.Version, "projectionUrl": item.Path}
		if item.AppliedAt != "" {
			metaOut["appliedAt"] = item.AppliedAt
		}
		if item.SourceTaskID != "" {
			metaOut["sourceTaskId"] = item.SourceTaskID
		}
		existingMeta[port] = metaOut
	}
	if len(existingOutputs) > 0 {
		data["outputs"] = existingOutputs
	}
	if len(existingMeta) > 0 {
		data["outputsMeta"] = existingMeta
	}
	return data
}

type workCanvasV1Node struct {
	ID         string                 `json:"id"`
	Type       *string                `json:"type,omitempty"`
	Position   *docengine.CanvasPoint `json:"position,omitempty"`
	ParentNode *string                `json:"parentNode,omitempty"`
	ZIndex     *float64               `json:"zIndex,omitempty"`
	Width      *float64               `json:"width,omitempty"`
	Height     *float64               `json:"height,omitempty"`
	Data       map[string]any         `json:"data"`
}

type workCanvasV1Document struct {
	LingdongCanvas bool                     `json:"lingdongCanvas"`
	Nodes          []workCanvasV1Node       `json:"nodes"`
	Edges          []map[string]any         `json:"edges"`
	Viewport       docengine.CanvasViewport `json:"viewport"`
}

func canvasEdgeToV1(edge docengine.CanvasEdgeRecord) map[string]any {
	out := map[string]any{
		"id":     edge.ID,
		"source": edge.Source,
		"target": edge.Target,
	}
	if edge.SourceHandle != nil {
		out["sourceHandle"] = *edge.SourceHandle
	}
	if edge.TargetHandle != nil {
		out["targetHandle"] = *edge.TargetHandle
	}
	if edge.Type != nil {
		out["type"] = *edge.Type
	}
	if edge.Label != nil {
		out["label"] = *edge.Label
	}
	for key, value := range edge.Data {
		if canvasEdgeKnownKeys[key] || canvasEdgeRuntimeKeys[key] || value == nil {
			continue
		}
		out[key] = cloneCanvasJSONValue(value)
	}
	return out
}

func canvasRecordToV1(record docengine.CanvasRecord, outputs map[string]map[string]workProjectedOutput) workCanvasV1Document {
	doc := workCanvasV1Document{
		LingdongCanvas: true,
		Nodes:          make([]workCanvasV1Node, 0, len(record.Nodes)),
		Edges:          make([]map[string]any, 0, len(record.Edges)),
		Viewport:       record.Viewport,
	}
	if doc.Viewport.Zoom <= 0 {
		doc.Viewport.Zoom = 1
	}
	for _, node := range record.Nodes {
		out := workCanvasV1Node{
			ID:         node.ID,
			Type:       node.Type,
			Position:   node.Position,
			ParentNode: node.ParentID,
			ZIndex:     node.ZIndex,
		}
		if node.Geometry != nil {
			out.Width = node.Geometry.Width
			out.Height = node.Geometry.Height
		}
		data := cloneCanvasJSONMap(node.Props)
		if data == nil {
			data = map[string]any{}
		}
		if node.Label != nil {
			data["label"] = *node.Label
		}
		data = mergeCanvasProjectedOutputs(data, outputs[node.ID])
		if node.Text != nil {
			if textPath, ok := canvasNodeTextPath(node.ID); ok {
				data["textPath"] = textPath
			}
		}
		out.Data = data
		doc.Nodes = append(doc.Nodes, out)
	}
	for _, edge := range record.Edges {
		doc.Edges = append(doc.Edges, canvasEdgeToV1(edge))
	}
	return doc
}

func marshalCanvasJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// materializeProjectCanvasFiles 把云项目 Y.Doc 中的全部画布与文本正文物化为待打包的工作区虚拟文件。
// 返回的 map 路径为工作区相对路径；没有云画布时返回空且 hasCanvases=false。
func materializeProjectCanvasFiles(ctx context.Context, projectID string) (map[string][]byte, bool, error) {
	records, err := loadProjectCanvasRecords(ctx, projectID)
	if err != nil {
		return nil, false, err
	}
	if len(records) == 0 {
		return nil, false, nil
	}
	outputs, err := loadProjectOutputsByNode(ctx, projectID)
	if err != nil {
		return nil, false, err
	}
	virtual := map[string][]byte{}
	for _, record := range records {
		cleanID, ok := normalizeWorkPackagePath(record.ID)
		if !ok || !isCanvasDocumentWorkspacePath(cleanID) {
			continue
		}
		doc := canvasRecordToV1(record, outputs)
		raw, err := marshalCanvasJSON(doc)
		if err != nil {
			return nil, false, errs.Internal.WithMessage("画布文档序列化失败")
		}
		virtual[cleanID] = append([]byte(nil), raw...)
		for _, node := range record.Nodes {
			if node.Text == nil {
				continue
			}
			textPath, ok := canvasNodeTextPath(node.ID)
			if !ok {
				continue
			}
			content := []byte(*node.Text)
			if content == nil {
				content = make([]byte, 0)
			}
			virtual[textPath] = content
		}
	}
	if len(virtual) == 0 {
		return nil, false, nil
	}
	return virtual, true, nil
}

func readBlobForCanvasCheck(ctx context.Context, blobID string, limit int64) ([]byte, error) {
	_, rc, _, err := blobService().Open(ctx, blobID)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// mergePackagedWorkspaceItems 合并工作区文件与 Y.Doc 物化文件：
// 云画布存在时以 Y.Doc 为画布唯一真相，跳过工作区里残留的旧画布 JSON；正文文件以 Y.Doc 文本覆盖。
func mergePackagedWorkspaceItems(
	ctx context.Context,
	items []workPackageItem,
	virtual map[string][]byte,
	hasCanvases bool,
) ([]workPackageItem, error) {
	merged := make([]workPackageItem, 0, len(items)+len(virtual))
	for _, item := range items {
		if _, exists := virtual[item.path]; exists {
			continue
		}
		if hasCanvases && isCanvasDocumentWorkspacePath(item.path) && item.blobID != "" {
			raw, err := readBlobForCanvasCheck(ctx, item.blobID, workCanvasDocumentMaxBytes)
			if err != nil {
				return nil, err
			}
			if int64(len(raw)) <= workCanvasDocumentMaxBytes {
				if _, ok := parseCanvasV1Bytes(raw); ok {
					continue
				}
			}
		}
		merged = append(merged, item)
	}
	for pathValue, data := range virtual {
		merged = append(merged, workPackageItem{
			path:   pathValue,
			data:   data,
			size:   int64(len(data)),
			method: workPackageCompressionMethod(pathValue),
		})
	}
	if len(merged) > worksvc.MaxProjectFiles {
		return nil, errs.InvalidParam.WithMessage(fmt.Sprintf("项目文件数超过上限（%d）", worksvc.MaxProjectFiles))
	}
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].path < merged[j].path })
	return merged, nil
}

// seedImportedCanvasDoc 把导入包里的画布文档写入新项目的初始 userDoc 快照。
func seedImportedCanvasDoc(projectID string, state []byte) error {
	if len(state) == 0 {
		return nil
	}
	return realtime.NewPGRoomStore(db.DB).SeedInitialDoc(projectID, state)
}

type workspaceCanvasSource struct {
	blobID string
	size   int64
}

// encodeCanvasStateFromWorkspace 读取项目工作区里的画布 JSON 与节点正文，编码为 userDoc 状态。
func encodeCanvasStateFromWorkspace(ctx context.Context, projectID string) ([]byte, error) {
	svc := blobService()
	byPath := map[string]workspaceCanvasSource{}
	after := ""
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		page, err := svc.ListPathsAfter(ctx, projectID, after, 1000)
		if err != nil {
			return nil, err
		}
		for i := range page {
			row := page[i]
			after = row.Path
			if row.Kind == "directory" || row.BlobID == "" {
				continue
			}
			byPath[row.Path] = workspaceCanvasSource{blobID: row.BlobID, size: row.Size}
		}
		if len(page) < 1000 {
			break
		}
	}
	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		if isCanvasDocumentWorkspacePath(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	textCache := map[string]string{}
	var records []docengine.CanvasRecord
	for _, p := range paths {
		src := byPath[p]
		if src.size > workCanvasDocumentMaxBytes {
			continue
		}
		raw, err := readBlobForCanvasCheck(ctx, src.blobID, workCanvasDocumentMaxBytes)
		if err != nil {
			return nil, err
		}
		parsed, ok := parseCanvasV1Bytes(raw)
		if !ok {
			continue
		}
		record := canvasRecordFromV1(p, parsed, func(textPath string) (string, bool) {
			if cached, ok := textCache[textPath]; ok {
				return cached, true
			}
			target, ok := byPath[textPath]
			if !ok || target.size > workCanvasTextMaxBytes {
				return "", false
			}
			content, err := readBlobForCanvasCheck(ctx, target.blobID, workCanvasTextMaxBytes)
			if err != nil {
				return "", false
			}
			textCache[textPath] = string(content)
			return textCache[textPath], true
		})
		records = append(records, record)
	}
	return encodeCanvasDocState(records)
}

// ensureImportedCanvasDoc 修复历史导入项目：工作区里已有画布 JSON，但协作文档尚无画布时，
// 把工作区画布与节点正文补写为文档初始状态（已有画布的项目保持不变）。
func ensureImportedCanvasDoc(ctx context.Context, projectID string, authorID uint64) error {
	records, err := loadProjectCanvasRecords(ctx, projectID)
	if err != nil {
		return err
	}
	if len(records) > 0 {
		return nil
	}
	state, err := encodeCanvasStateFromWorkspace(ctx, projectID)
	if err != nil || len(state) == 0 {
		return err
	}
	store := realtime.NewPGRoomStore(db.DB)
	snapshot, _, updates, err := store.Load(projectID)
	if err != nil {
		return err
	}
	if len(snapshot) == 0 && len(updates) == 0 {
		return store.SeedInitialDoc(projectID, state)
	}
	_, err = store.AppendDocUpdate(projectID, authorID, state)
	return err
}
