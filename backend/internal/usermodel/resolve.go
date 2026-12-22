package usermodel

import (
	"context"
	"strings"

	"lingdong-api/internal/db"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/service/contract"
)

// Resolved 是一条模型条目的**执行期解析结果**。
//
// 自定义模型（BYOK）已整体清退：执行期只有云端条目，`IsCloud` 恒为 true，
// 不存在用户适配器/渠道/密钥。
type Resolved struct {
	Entry   ModelEntry
	IsCloud bool
}

// Resolve 按 entryId 解析一条用户模型。
func Resolve(ctx context.Context, userID uint64, entryID string) (*Resolved, error) {
	snap, err := Load(ctx, userID)
	if err != nil {
		return nil, err
	}
	entry, ok := snap.FindModel(entryID)
	if !ok {
		// 云端条目不落用户配置：按契约回落（见 cloudEntry）。
		if modelID, isCloud := strings.CutPrefix(entryID, cloudEntryPrefix); isCloud {
			if entry, ok := cloudEntry(modelID); ok {
				return &Resolved{Entry: entry, IsCloud: true}, nil
			}
		}
		return nil, ErrModelNotFound
	}
	return resolveEntry(ctx, userID, snap, entry)
}

// ResolveByProviderModel 按 providerId+modelId 反查模型（entryId 缺失时的兜底）。
//
// 为什么需要：画布契约把 entryId 定义为可选（`ai-api.ts:78`），而桌面/Web 都只稳定
// 携带 providerId+modelId。没有这条路径时，任何 LLM 节点都会 400。
//
// 匹配口径与桌面 `findEntryByProvider` 一致：
// ResolveByProviderModel 按 providerId+modelId 反查模型（entryId 缺失时的兜底）。
//
// 为什么需要：画布契约把 entryId 定义为可选（`ai-api.ts:78`），而桌面/Web 都只稳定
// 携带 providerId+modelId。没有这条路径时，任何 LLM 节点都会 400。
//
// **自定义模型（BYOK）已整体清退**：只匹配云端条目。`providerId` 不是 `cloud`
// 时直接落空（自有渠道模型已下线），由 `ResolveCloudByModel` 兜底。
func ResolveByProviderModel(ctx context.Context, userID uint64, providerID, modelID string) (*Resolved, error) {
	providerID = strings.TrimSpace(providerID)
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return nil, ErrModelNotFound
	}
	if providerID != CloudVendorID {
		return nil, ErrModelNotFound
	}
	snap, err := Load(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, entry := range snap.Models {
		if isCloudModel(entry) && (entry.ModelID == modelID || entry.ID == "cloud:"+modelID) {
			return resolveEntry(ctx, userID, snap, entry)
		}
	}
	if entry, ok := cloudEntry(modelID); ok {
		return &Resolved{Entry: entry, IsCloud: true}, nil
	}
	return nil, ErrModelNotFound
}

// ResolveCloudByModel 只按模型 id 找**云端**条目。
//
// 为什么需要它：画布下发的 `providerId` 是契约里的厂商标识（如 `kling`），
// 不是 `CloudVendorID`，按 provider+model 匹配会全部落空。这里只看模型 id，
// 且**只匹配云端条目**，不会误命中同名的自有渠道模型。
func ResolveCloudByModel(ctx context.Context, userID uint64, modelID string) (*Resolved, error) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return nil, ErrModelNotFound
	}
	snap, err := Load(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, entry := range snap.Models {
		if !isCloudModel(entry) {
			continue
		}
		if entry.ModelID == modelID || entry.ID == "cloud:"+modelID {
			return &Resolved{Entry: entry, IsCloud: true}, nil
		}
	}
	if entry, ok := cloudEntry(modelID); ok {
		return &Resolved{Entry: entry, IsCloud: true}, nil
	}
	return nil, ErrModelNotFound
}

// cloudEntryPrefix 是云端条目的固定 id 前缀（与前端 `cloud:<model>` 一致）。
const cloudEntryPrefix = "cloud:"

// cloudEntry 按平台契约合成一条云端条目。
//
// 云端条目由契约现算、**从不写入**用户配置（前端 `cloud-entry-registry`），
// 执行期只能按模型 id 从契约回落；否则画布选中的云端模型一律解析不到
// （chat 404 / media 400 / agent 模型缺失 / LLM 网关失败）。
// 契约读失败按「未找到」处理：与配置里没有这条条目同一语义。
func cloudEntry(modelID string) (ModelEntry, bool) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return ModelEntry{}, false
	}
	snap, err := contract.Public(db.DB)
	if err != nil || snap == nil {
		return ModelEntry{}, false
	}
	return cloudEntryFrom(snap, modelID)
}

// cloudEntryFrom 是纯函数：契约快照 → 云端条目（按模型 id 取第一条）。
func cloudEntryFrom(snap *contract.Snapshot, modelID string) (ModelEntry, bool) {
	if snap == nil {
		return ModelEntry{}, false
	}
	for _, element := range snap.Contract.Models {
		if element.Model == modelID {
			return cloudEntryOf(element), true
		}
	}
	return ModelEntry{}, false
}

// cloudEntryOf 把契约元素投影成执行期条目（唯一转换点）。
func cloudEntryOf(element modelcontract.ModelElement) ModelEntry {
	imageEdit := element.Capabilities.Image != nil && element.Capabilities.Image.Edit
	return ModelEntry{
		ID:         cloudEntryPrefix + element.Model,
		VendorID:   CloudVendorID,
		ModelID:    element.Model,
		Capability: string(element.Capability),
		Enabled:    true,
		ImageEdit:  imageEdit,
	}
}

// resolveEntry 把一条条目解析成执行态。
//
// **自定义模型（BYOK）已整体清退**：只认云端条目。用户配置里残留的自有模型条目
// 一律按「不可用」处理，不再构造用户适配器/渠道（那需要密钥与适配器注册表）。
func resolveEntry(_ context.Context, _ uint64, _ *Snapshot, entry ModelEntry) (*Resolved, error) {
	if isCloudModel(entry) {
		return &Resolved{Entry: entry, IsCloud: true}, nil
	}
	return nil, ErrModelNotFound
}

func isCloudModel(entry ModelEntry) bool {
	return strings.HasPrefix(entry.ID, "cloud:") || entry.VendorID == CloudVendorID
}
