package canvasapi

import (
	"context"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/usermodel"
)

// 模型策略（云端权威）：显式 override 由调用方先行处理；缺省回退统一走 selectModelFallback
//（项目默认 → 用户路由 → 服务端默认 → 自动首个可用）。
// 与桌面 TS 内核 `packages/shared/src/ai/model-policy.ts` 同序；新规则必须两端同时改并过黄金用例。

// selectModelFallback 按固定顺序选择默认模型：项目默认 → 用户路由 → 服务端默认 → 首个可用。
//
// routing 由调用方按各自既有错误策略加载（媒体忽略加载失败继续回退，助手直接返回错误），
// 这里只负责顺序与可用性判定；resolve 返回 false 表示该 id 不可解析或非云端。
func selectModelFallback(
	projectDefault string,
	routing []string,
	serverDefault string,
	resolve func(id string) (*usermodel.Resolved, bool),
	accept func(entry usermodel.ModelEntry) bool,
	auto func() []usermodel.ModelEntry,
) (*usermodel.Resolved, bool) {
	if projectDefault != "" {
		if resolved, ok := resolve(projectDefault); ok && accept(resolved.Entry) {
			return resolved, true
		}
	}
	for _, id := range routing {
		if resolved, ok := resolve(id); ok && accept(resolved.Entry) {
			return resolved, true
		}
	}
	if serverDefault != "" {
		if resolved, ok := resolve(serverDefault); ok && accept(resolved.Entry) {
			return resolved, true
		}
	}
	for _, entry := range auto() {
		if accept(entry) {
			return &usermodel.Resolved{Entry: entry, IsCloud: true}, true
		}
	}
	return nil, false
}

func isCloudResolved(resolved *usermodel.Resolved) bool {
	return resolved != nil && resolved.IsCloud
}

func imageEditEntryUsable(entry usermodel.ModelEntry) bool {
	return entry.Enabled && entry.Capability == "image" && entry.ImageEdit
}

// resolveImageEditFallback 图片编辑精确槽：按候选顺序取首个可用且支持 image.edit 的云端条目；
// 不自动选首候选。与 TS resolveImageEditSelection 同序（项目 imageEdit → 用户全局 → 服务端默认图片模型）。
func resolveImageEditFallback(
	candidates []string,
	resolve func(id string) (*usermodel.Resolved, bool),
) (*usermodel.Resolved, bool) {
	for _, raw := range candidates {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if resolved, ok := resolve(id); ok && imageEditEntryUsable(resolved.Entry) {
			return resolved, true
		}
	}
	return nil, false
}

func resolveImageEditForUser(
	ctx context.Context,
	uid uint64,
	candidates ...string,
) (*usermodel.Resolved, bool) {
	return resolveImageEditFallback(candidates, func(id string) (*usermodel.Resolved, bool) {
		return resolveCloudEntryID(ctx, uid, id)
	})
}

func normalizeCloudEntryID(entryID string) string {
	id := strings.TrimSpace(entryID)
	if id == "" || strings.HasPrefix(id, "cloud:") {
		return id
	}
	return "cloud:" + id
}

func resolveCloudEntryID(ctx context.Context, uid uint64, entryID string) (*usermodel.Resolved, bool) {
	id := normalizeCloudEntryID(entryID)
	if id == "" {
		return nil, false
	}
	resolved, err := usermodel.Resolve(ctx, uid, id)
	return resolved, err == nil && isCloudResolved(resolved)
}

// projectCanvasDefault 读取项目 settings.canvas.<slot>.modelEntryId（唯一项目默认读取映射）。
func projectCanvasDefault(ctx context.Context, uid uint64, projectID, slot string) string {
	if strings.TrimSpace(projectID) == "" || uid == 0 {
		return ""
	}
	canvas := agentProjectSettings(ctx, uid, projectID)
	entry, ok := canvas[slot].(map[string]any)
	if !ok {
		return ""
	}
	id, _ := entry["modelEntryId"].(string)
	return strings.TrimSpace(id)
}

// pricingDefaultForSlot 读取服务端只读默认（/api/pricing.defaults）并按槽位映射。
func pricingDefaultForSlot(slot string) string {
	snap, err := pricing.Get()
	if err != nil || snap == nil {
		return ""
	}
	modality := slot
	switch slot {
	case "assistant":
		modality = "chat"
	case "tts":
		modality = "audio"
	case "imageEdit":
		modality = "imageEdit"
	}
	return strings.TrimSpace(snap.Defaults[modality])
}

func slotOfMediaInput(in canvasMediaInput) string {
	if slot := strings.TrimSpace(in.Slot); slot != "" {
		return slot
	}
	switch in.MediaType {
	case "image":
		return "image"
	case "video":
		return "video"
	default:
		return "tts"
	}
}

func capabilityOfSlot(slot string) string {
	if slot == "assistant" {
		return "llm"
	}
	return slot
}

// projectCreationCanvasDefaults 项目首次创建时的六槽默认快照（按 cloud scope 全局生效默认解析）。
// 只写入可解析且可用的槽位；imageEdit 走精确要求（capability=image 且契约 image.edit），
// 用户显式配置优先，未配置回退服务端默认图片模型，不自动选首模型。
func projectCreationCanvasDefaults(ctx context.Context, uid uint64) map[string]any {
	out := map[string]any{}
	snap, err := usermodel.Load(ctx, uid)
	if err != nil || snap == nil {
		return out
	}
	cloud, err := usermodel.CloudModels()
	if err != nil {
		return out
	}
	resolve := func(id string) (*usermodel.Resolved, bool) { return resolveCloudEntryID(ctx, uid, id) }
	auto := func() []usermodel.ModelEntry { return cloud }
	for _, slot := range []string{"assistant", "image", "video", "tts", "audioCaption", "music"} {
		accept := func(entry usermodel.ModelEntry) bool { return slotEntryUsable(entry, slot) }
		if resolved, ok := selectModelFallback("", snap.Routing[capabilityOfSlot(slot)], pricingDefaultForSlot(slot), resolve, accept, auto); ok {
			out[slot] = map[string]any{"modelEntryId": resolved.Entry.ID}
		}
	}
	if resolved, ok := resolveImageEditForUser(
		ctx,
		uid,
		snap.ImageEditModel,
		pricingDefaultForSlot("imageEdit"),
		pricingDefaultForSlot("image"),
	); ok {
		out["imageEdit"] = map[string]any{"modelEntryId": resolved.Entry.ID}
	}
	return out
}

// resolveCanvasModelForProject 云端媒体模型解析（显式严格；缺省按 slot 走项目默认→全局→服务端→自动）。
func resolveCanvasModelForProject(ctx context.Context, uid uint64, projectID string, in canvasMediaInput) (*usermodel.Resolved, error) {
	slot := slotOfMediaInput(in)
	if entryID := strings.TrimSpace(in.EntryID); entryID != "" {
		if resolved, ok := resolveCloudEntryID(ctx, uid, entryID); ok && slotEntryUsable(resolved.Entry, slot) {
			return resolved, nil
		}
		return nil, errCanvasModelExplicitUnavailable
	}
	if modelID := strings.TrimSpace(in.ModelID); modelID != "" {
		if resolved, err := usermodel.ResolveCloudByModel(ctx, uid, modelID); err == nil && resolved != nil {
			if slotEntryUsable(resolved.Entry, slot) {
				return resolved, nil
			}
			return nil, errCanvasModelExplicitUnavailable
		}
	}
	if slot == "imageEdit" {
		var imageEditModel string
		if uid != 0 {
			if snap, err := usermodel.Load(ctx, uid); err == nil && snap != nil {
				imageEditModel = snap.ImageEditModel
			}
		}
		if resolved, ok := resolveImageEditForUser(
			ctx,
			uid,
			projectCanvasDefault(ctx, uid, projectID, "imageEdit"),
			imageEditModel,
			pricingDefaultForSlot("imageEdit"),
			pricingDefaultForSlot("image"),
		); ok {
			return resolved, nil
		}
		return nil, errCanvasModelMissing
	}
	var routing []string
	if uid != 0 {
		if snap, err := usermodel.Load(ctx, uid); err == nil && snap != nil {
			routing = snap.Routing[capabilityOfSlot(slot)]
		}
	}
	if resolved, ok := selectModelFallback(
		projectCanvasDefault(ctx, uid, projectID, slot),
		routing,
		pricingDefaultForSlot(slot),
		func(id string) (*usermodel.Resolved, bool) { return resolveCloudEntryID(ctx, uid, id) },
		func(entry usermodel.ModelEntry) bool { return slotEntryUsable(entry, slot) },
		func() []usermodel.ModelEntry {
			all, err := usermodel.CloudModels()
			if err != nil {
				return nil
			}
			return all
		},
	); ok {
		return resolved, nil
	}
	return nil, errCanvasModelMissing
}

// slotEntryUsable 是云端条目在某槽位的统一可用性判据（与 TS 内核 modelEntryAvailability 对齐）：
// 启用 + 能力匹配；assistant 复用 agentEntryUsable（llm）；music 需契约声明 music.generate（仅作词模型不可用于作曲）。
func slotEntryUsable(entry usermodel.ModelEntry, slot string) bool {
	if slot == "assistant" {
		return agentEntryUsable(entry, false)
	}
	if slot == "imageEdit" {
		return imageEditEntryUsable(entry)
	}
	if !entry.Enabled || entry.Capability != capabilityOfSlot(slot) {
		return false
	}
	if slot == "music" {
		element := agentContractModel(entry)
		return element != nil && hasShape(element, modelcontract.MusicGenerate)
	}
	if slot == "audioCaption" {
		element := agentContractModel(entry)
		return element != nil && hasShape(element, modelcontract.AudioCaptions)
	}
	return true
}

// projectModelPolicy GET /projects/:pid/model-policy —— 云端执行面的默认模型视图（只读展示用）。
// 与 agent/chat 共用同一回退序与判据，供桌面端云项目助手展示与服务端实际执行保持一致。
func projectModelPolicy(c *gin.Context) {
	uid := c.GetUint64("user_id")
	projectID := c.Param("pid")
	if _, ok := projectAccess(c, projectID, acl.CapRead); !ok {
		return
	}
	response.OK(c, gin.H{"slots": resolveProjectModelPolicy(c.Request.Context(), uid, projectID)})
}

func resolveProjectModelPolicy(ctx context.Context, uid uint64, projectID string) map[string]string {
	out := map[string]string{}
	snap, err := usermodel.Load(ctx, uid)
	if err != nil || snap == nil {
		return out
	}
	cloud, err := usermodel.CloudModels()
	if err != nil {
		return out
	}
	resolve := func(id string) (*usermodel.Resolved, bool) { return resolveCloudEntryID(ctx, uid, id) }
	auto := func() []usermodel.ModelEntry { return cloud }
	for _, slot := range []string{"assistant", "image", "video", "tts", "audioCaption", "music"} {
		accept := func(entry usermodel.ModelEntry) bool { return slotEntryUsable(entry, slot) }
		if resolved, ok := selectModelFallback(
			projectCanvasDefault(ctx, uid, projectID, slot),
			snap.Routing[capabilityOfSlot(slot)],
			pricingDefaultForSlot(slot),
			resolve,
			accept,
			auto,
		); ok {
			out[slot] = resolved.Entry.ID
		}
	}
	imageEditID := projectCanvasDefault(ctx, uid, projectID, "imageEdit")
	if resolved, ok := resolveImageEditForUser(
		ctx,
		uid,
		imageEditID,
		snap.ImageEditModel,
		pricingDefaultForSlot("imageEdit"),
		pricingDefaultForSlot("image"),
	); ok {
		out["imageEdit"] = resolved.Entry.ID
	}
	return out
}

// mergeProjectSettingsFields 与桌面 core `mergeCanvasProjectSettings` / `mergeProjectMediaDefaults` 同语义：
// settings.canvas、settings.mediaDefaults 字段级合并（空串清空字段），其余键整值替换。
func mergeProjectSettingsFields(existing, patch map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range existing {
		out[key] = value
	}
	for key, value := range patch {
		switch key {
		case "canvas":
			out[key] = mergeNestedSlotSettings(out[key], value)
		case "mediaDefaults":
			out[key] = mergeNestedSlotSettings(out[key], value)
		default:
			out[key] = value
		}
	}
	return out
}

func mergeNestedSlotSettings(base any, patch any) map[string]any {
	out := map[string]any{}
	if baseMap, ok := base.(map[string]any); ok {
		for key, value := range baseMap {
			if m, isMap := value.(map[string]any); isMap {
				out[key] = copyMap(m)
			} else {
				out[key] = value
			}
		}
	}
	patchMap, ok := patch.(map[string]any)
	if !ok {
		return out
	}
	for key, value := range patchMap {
		patchSlot, isPatchMap := value.(map[string]any)
		if !isPatchMap {
			out[key] = value
			continue
		}
		slot := map[string]any{}
		if existingSlot, ok := out[key].(map[string]any); ok {
			for k, v := range existingSlot {
				slot[k] = v
			}
		}
		for k, v := range patchSlot {
			slot[k] = v
		}
		out[key] = slot
	}
	return out
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

var (
	errCanvasModelExplicitUnavailable = errors.New("所选模型不可用，请重新选择")
	errCanvasModelMissing             = errors.New("尚未配置可用的默认模型，请在项目设置或全局设置中选择")
)
