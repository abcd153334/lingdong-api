package contract

import (
	"errors"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/pricing"
)

// Get 返回某个模型当前的契约作者行。
func Get(db *gorm.DB, modelID string) (*model.ModelContract, error) {
	var row model.ModelContract
	if err := db.First(&row, "model_id = ?", modelID).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// RenderContract 把当前 authoring 数据编译成单个模型对象。
//
// 没有契约行时返回 (nil, 0, nil)，供管理端区分“未配置”与“读取失败”。
func RenderContract(db *gorm.DB, m model.Model) (*modelcontract.ModelElement, uint64, error) {
	var row model.ModelContract
	err := db.First(&row, "model_id = ?", m.ID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	payload, err := DecodePayload(row.Payload)
	if err != nil {
		return nil, row.Version, err
	}
	element, issues := CompileModel(m, payload, projectionFor(m))
	if len(issues) > 0 {
		logger.L().Warn("模型契约回显存在体检问题",
			zap.String("model", m.ID), zap.Any("issues", issues))
	}
	return &element, row.Version, nil
}

// Save 校验并保存 authoring 数据；base 非 nil 时启用 version 乐观锁。
//
// display / billing 不接收客户端值：统一由 models 行投影后覆盖。
func Save(db *gorm.DB, modelID string, raw []byte, userID uint64, base *uint64) (*model.ModelContract, error) {
	var m model.Model
	if err := db.First(&m, "id = ?", modelID).Error; err != nil {
		return nil, err
	}
	payload, err := DecodePayload(raw)
	if err != nil {
		return nil, err
	}
	element, issues := CompileModel(m, payload, projectionFor(m))
	if len(issues) > 0 {
		return nil, &ValidationError{Issues: issues}
	}
	stored, err := payload.Marshal()
	if err != nil {
		return nil, err
	}
	hash := ElementHash(element)

	now := time.Now()
	if base != nil {
		var current model.ModelContract
		err := db.First(&current, "model_id = ?", modelID).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			if *base != 0 && *base != 1 {
				return nil, &ErrVersionConflict{Current: 0}
			}
			row := model.ModelContract{
				ModelID: modelID, Version: 1, ContractHash: hash,
				Payload: model.JSON(stored), UpdatedBy: userID, UpdatedAt: now,
			}
			if err := db.Create(&row).Error; err != nil {
				return nil, err
			}
		case err != nil:
			return nil, err
		default:
			if current.Version != *base {
				return nil, &ErrVersionConflict{Current: current.Version}
			}
			result := db.Model(&model.ModelContract{}).
				Where("model_id = ? AND version = ?", modelID, *base).
				Updates(map[string]any{
					"payload": stored, "contract_hash": hash, "updated_by": userID,
					"updated_at": now, "version": gorm.Expr("model_contracts.version + 1"),
				})
			if result.Error != nil {
				return nil, result.Error
			}
			if result.RowsAffected == 0 {
				return nil, &ErrVersionConflict{Current: current.Version}
			}
		}
	} else {
		// 内容没变就不写。
		//
		// 这条路径（base=nil）是 Rebuild 用的：每次启动都会为全部内置模型重编译一遍
		// 契约。无条件 upsert 的代价是每次重启都把几十份大 JSON 重写一次、version
		// 无意义地 +1，并让定价缓存失效；跨机房数据库单条写入约 300ms，几十个模型
		// 就是几十秒的启动时间。hash 覆盖契约的全部语义内容，相同即无需落库。
		var current model.ModelContract
		curErr := db.First(&current, "model_id = ?", modelID).Error
		switch {
		case curErr == nil && current.ContractHash == hash:
			return &current, nil
		case errors.Is(curErr, gorm.ErrRecordNotFound):
			// 新建：走下面的 upsert
		case curErr != nil:
			return nil, curErr
		}
		row := model.ModelContract{
			ModelID: modelID, Version: 1, ContractHash: hash,
			Payload: model.JSON(stored), UpdatedBy: userID, UpdatedAt: now,
		}
		if err := db.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "model_id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"payload": stored, "contract_hash": hash, "updated_by": userID,
				"updated_at": now, "version": gorm.Expr("model_contracts.version + 1"),
			}),
		}).Create(&row).Error; err != nil {
			return nil, err
		}
	}

	var saved model.ModelContract
	if err := db.First(&saved, "model_id = ?", modelID).Error; err != nil {
		return nil, err
	}
	Invalidate()
	return &saved, nil
}

// projectionFor 优先用定价目录补充供应商展示信息；模型未上架时退回 models 行。
func projectionFor(m model.Model) Projection {
	var pm *pricing.PublicModel
	if pub, err := pricing.Public(iconref.BrowserBase); err == nil {
		for i := range pub.Models {
			if pub.Models[i].ID == m.ID {
				pm = &pub.Models[i]
				break
			}
		}
	}
	return Project(m, pm)
}
