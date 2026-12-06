package contract

import (
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/configsync"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/pricing"
)

// Snapshot 是编译后的公开目录。Modalities 供 API key 的模态白名单过滤。
type Snapshot struct {
	Contract   modelcontract.ModelContract
	Modalities map[string]string
}

// cacheTTL 是契约快照的兜底有效期。
//
// 保存/模型变更会立即 Invalidate；TTL 只兜底多副本场景下没收到广播的情况，
// 与定价缓存同一量级（10s）。
const cacheTTL = 10 * time.Second

var (
	cacheMu  sync.RWMutex
	cached   *Snapshot
	cachedAt time.Time
)

// Public 返回当前公开目录（内存缓存 + 10s 兜底）。
//
// 只包含「有契约行 + 模型可路由 + 编译通过」的模型；坏行只跳过自己，
// 不拖垮整个目录。返回的快照不可被调用方修改。
func Public(db *gorm.DB) (*Snapshot, error) {
	now := time.Now()
	cacheMu.RLock()
	hit, at := cached, cachedAt
	cacheMu.RUnlock()
	if hit != nil && now.Sub(at) < cacheTTL {
		return hit, nil
	}

	snap, err := build(db)
	if err != nil {
		return nil, err
	}
	cacheMu.Lock()
	cached = snap
	cachedAt = time.Now()
	cacheMu.Unlock()
	return snap, nil
}

func build(db *gorm.DB) (*Snapshot, error) {
	var rows []model.ModelContract
	if err := db.Order("model_id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	snap := &Snapshot{Modalities: map[string]string{}}
	if len(rows) == 0 {
		compiled, _ := Compile(nil)
		snap.Contract = *compiled
		return snap, nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ModelID)
	}
	var models []model.Model
	if err := db.Where("id IN ?", ids).Find(&models).Error; err != nil {
		return nil, err
	}
	modelByID := make(map[string]model.Model, len(models))
	for _, m := range models {
		modelByID[m.ID] = m
	}

	pub, err := pricing.Public(iconref.BrowserBase)
	if err != nil {
		return nil, err
	}
	onSale := make(map[string]*pricing.PublicModel, len(pub.Models))
	for i := range pub.Models {
		onSale[pub.Models[i].ID] = &pub.Models[i]
	}

	inputs := make([]Input, 0, len(rows))
	for _, row := range rows {
		m, ok := modelByID[row.ModelID]
		if !ok {
			continue
		}
		pm, ok := onSale[row.ModelID]
		if !ok {
			// 模型未上架（无启用绑定）：目录不承诺不可路由的能力。
			continue
		}
		payload, err := DecodePayload(row.Payload)
		if err != nil {
			logger.L().Warn("跳过无法解码的模型契约", zap.String("model", row.ModelID), zap.Error(err))
			continue
		}
		inputs = append(inputs, Input{Model: m, Payload: payload, Projection: Project(m, pm)})
	}
	compiled, issues := Compile(inputs)
	for _, issue := range issues {
		logger.L().Warn("跳过体检失败的模型契约", zap.String("issue", issue.Error()))
	}
	snap.Contract = *compiled
	for _, element := range compiled.Models {
		if m, ok := modelByID[element.Model]; ok {
			snap.Modalities[element.Model] = m.Modality
		}
	}
	return snap, nil
}

func finalize(c *modelcontract.ModelContract) {
	now := time.Now().UTC()
	c.GeneratedAt = &now
	c.ContractHash = CanonicalHash(c)
}

// Invalidate 清本机缓存、广播本机 SSE，并通知其它副本。
func Invalidate() {
	// 模型/渠道/规格变更同时影响定价派生结果；与旧的 manifest.Invalidate 保持同一口径。
	pricing.InvalidatePricingCache()
	InvalidateLocal()
	configsync.NotifyManifest()
}

// InvalidateLocal 只清本机缓存并通知本机 SSE；供 Redis 订阅回调使用。
func InvalidateLocal() {
	cacheMu.Lock()
	cached = nil
	cacheMu.Unlock()
	Broadcast()
}
