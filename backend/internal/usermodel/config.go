// Package usermodel 提供**用户级 AI 配置**的服务端只读解析（执行期解析模型条目）。
//
// 边界（改之前先读）：
//   - 配置本体沿用 `user_data.settings.ai`，本包只做只读解析；
//   - **自定义模型（BYOK）已整体清退**：密钥库、声明式适配器、用户渠道都已下线，
//     执行期只认云端契约模型（见 resolve.go）；
//   - 本包**不写**配置本体：写入统一由 canvasapi 委托 `userdata.Put` 完成。
package usermodel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

const (
	// ConfigNamespace 是用户 AI 配置所在的 user_data 命名空间。
	ConfigNamespace = "settings.ai"
	// ConfigItemKey 是设置域固定 key。
	ConfigItemKey = "default"
	// CloudVendorID 是云端平台模型的固定厂商 id（与前端契约一致）。
	CloudVendorID = "cloud"
)

var (
	// ErrModelNotFound 表示配置里没有这条模型条目。
	ErrModelNotFound = errors.New("usermodel: model not found")
	// ErrVendorNotFound 表示配置里没有这家厂商。
	ErrVendorNotFound = errors.New("usermodel: vendor not found")
)

// ModelEntry 是配置里模型条目的最小投影。
//
// 自定义模型（BYOK）已整体清退：执行期只会拿到云端契约条目（见 resolve.go 的
// `cloudEntryOf`），历史配置里的适配器 / 方言 / 线协议 / 参数 / 能力字段不再被任何
// 链路读取，这里一并删除，避免留下恒为空的历史字段。
type ModelEntry struct {
	ID          string `json:"id"`
	VendorID    string `json:"vendorId"`
	ModelID     string `json:"modelId"`
	DisplayName string `json:"displayName"`
	Capability  string `json:"capability"`
	Enabled     bool   `json:"enabled"`
	/** 契约能力投影：仅图片模型有意义（capabilities.image.edit） */
	ImageEdit bool `json:"-"`
}

// Routing 是「能力 → 回退链」的投影。
type Routing map[string][]string

// Snapshot 是一次配置读取的快照。
type Snapshot struct {
	Models         []ModelEntry
	Routing        Routing
	ImageEditModel string
	Revision       int64
}

// Load 读取用户 AI 配置快照。
//
// 未登录/未同步过（无行）返回空快照；坏 JSON 也返回空快照而不是错误 ——
// AI 设置页必须能打开，坏数据由页面提示"配置损坏，请重新保存"，
// 而不是让整页 500（历史上前端一次坏写会让设置页永久打不开）。
func Load(ctx context.Context, userID uint64) (*Snapshot, error) {
	var row model.UserData
	err := db.DB.WithContext(ctx).Where(
		"user_id = ? AND app_id = ? AND namespace = ? AND item_key = ?",
		userID, 0, ConfigNamespace, ConfigItemKey,
	).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &Snapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	var raw struct {
		Models         []ModelEntry `json:"aiModels"`
		Routing        Routing      `json:"modelRouting"`
		ImageEditModel string       `json:"imageEditModel"`
	}
	if len(row.Value) > 0 {
		if err := json.Unmarshal(row.Value, &raw); err != nil {
			return &Snapshot{Revision: row.Revision}, nil
		}
	}
	return &Snapshot{
		Models:         raw.Models,
		Routing:        raw.Routing,
		ImageEditModel: strings.TrimSpace(raw.ImageEditModel),
		Revision:       row.Revision,
	}, nil
}

// FindModel 按 entryId 线性查找（单用户模型量级很小）。

func (s *Snapshot) FindModel(entryID string) (ModelEntry, bool) {
	for _, m := range s.Models {
		if m.ID == entryID {
			return m, true
		}
	}
	return ModelEntry{}, false
}

// IsRetiredEntry 判断 entryID 是否命中用户配置里**已清退的非云端条目**。
//
// 用途：调用方解析失败时区分「模型不存在」与「选中了已下线的自定义模型」，
// 后者要回 `custom_model_retired`（与前端同名错误码），否则用户只会看到「模型未找到」。
// 读取失败 / 无配置一律按 false 处理（不猜）。
func IsRetiredEntry(ctx context.Context, userID uint64, entryID string) bool {
	entryID = strings.TrimSpace(entryID)
	if entryID == "" {
		return false
	}
	snap, err := Load(ctx, userID)
	if err != nil || snap == nil {
		return false
	}
	entry, ok := snap.FindModel(entryID)
	if !ok {
		return false
	}
	return !isCloudModel(entry)
}
