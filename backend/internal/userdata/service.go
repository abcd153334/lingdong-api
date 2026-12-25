// Package userdata 提供**用户级键值数据**（设置域 + 插件状态）的读写与增量同步。
//
// 契约要点（与 `docs/架构总览.md` 的「用户数据」条目一致）：
//   - 表结构：`user_data` 存行，`user_data_clock` 按 (user_id, app_id) 取号；
//   - 命名空间白名单与单行上限来自生成物（`namespaces.json` → `namespaces.gen.go`），
//     这里不手写第二份；
//   - 写入为 LWW：`baseRevision` 落后于服务端值时返回 `conflict=true` + 服务端值，
//     单条冲突不影响同一请求的其它条；
//   - 读取用 `revision` 游标增量拉取，单次最多 `MaxPageSize` 行。
package userdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"strconv"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

const (
	// DefaultItemKey 是设置域条目的固定 key。
	DefaultItemKey = "default"
	// MaxPageSize 是单次拉取的硬上限：客户端按 nextSince 循环，避免一次响应过大。
	MaxPageSize = 200
	// defaultSchemaVersion 是未声明版本时的落库值。
	defaultSchemaVersion int16 = 1
)

// keyPatterns 是命名空间 key 校验正则（构建一次复用；规则仍以生成物为准）。
var keyPatterns = func() map[string]*regexp.Regexp {
	out := make(map[string]*regexp.Regexp)
	for _, rule := range Rules() {
		out[rule.Name] = regexp.MustCompile(rule.KeyPattern)
	}
	return out
}()

// PutItem 是一条写入请求。
type PutItem struct {
	Namespace     string          `json:"namespace"`
	Key           string          `json:"key"`
	Value         json.RawMessage `json:"value"`
	SchemaVersion int16           `json:"schemaVersion,omitempty"`
	// BaseRevision 是客户端读到的行版本；0 表示不参与冲突判定（强制覆盖）。
	BaseRevision int64 `json:"baseRevision,omitempty"`
}

// PutResult 是单条写入结果。
type PutResult struct {
	Namespace string          `json:"namespace"`
	Key       string          `json:"key"`
	Revision  int64           `json:"revision"`
	Conflict  bool            `json:"conflict,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
}

// PullItem 是一条下发数据。
type PullItem struct {
	Namespace     string          `json:"namespace"`
	Key           string          `json:"key"`
	SchemaVersion int16           `json:"schemaVersion"`
	Revision      int64           `json:"revision"`
	Value         json.RawMessage `json:"value"`
	UpdatedAt     string          `json:"updatedAt"`
}

// List 按 revision 游标读取用户数据。
//
// since<=0 表示全量（full=true）；单次最多 limit 行，还有剩余时 nextSince>0，
// 客户端应以 nextSince 继续拉取直到 0。
func List(ctx context.Context, userID, appID uint64, since int64, limit int) (revision int64, full bool, items []PullItem, nextSince int64, err error) {
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	full = since <= 0
	items = make([]PullItem, 0, limit)

	rows := make([]model.UserData, 0, limit+1)
	query := db.DB.WithContext(ctx).Where("user_id = ? AND app_id = ?", userID, appID)
	if !full {
		query = query.Where("revision > ?", since)
	}
	if err = query.Order("revision ASC, id ASC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return 0, full, nil, 0, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		nextSince = rows[len(rows)-1].Revision
	}
	for _, row := range rows {
		items = append(items, PullItem{
			Namespace:     row.Namespace,
			Key:           row.ItemKey,
			SchemaVersion: row.SchemaVersion,
			Revision:      row.Revision,
			Value:         json.RawMessage(row.Value),
			UpdatedAt:     row.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	revision, err = clockRevision(ctx, userID, appID)
	return revision, full, items, nextSince, err
}

// GetItem 读取单个用户数据条目（不存在返回 nil, nil）。
//
// 供专用服务（如长期记忆）复用同一张表与同一份白名单，避免走 List 全表扫描。
func GetItem(ctx context.Context, userID, appID uint64, namespace, key string) (*PullItem, error) {
	var row model.UserData
	err := db.DB.WithContext(ctx).
		Where("user_id = ? AND app_id = ? AND namespace = ? AND item_key = ?", userID, appID, namespace, key).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &PullItem{
		Namespace:     row.Namespace,
		Key:           row.ItemKey,
		SchemaVersion: row.SchemaVersion,
		Revision:      row.Revision,
		Value:         json.RawMessage(row.Value),
		UpdatedAt:     row.UpdatedAt.UTC().Format(time.RFC3339),
	}, nil
}

// MutateItem 在事务内对单个条目做原子读改写（用于需要严格 CAS 的专用数据，如长期记忆）。
//
// 与批量 LWW `Put` 的差别：以 (userID, appID, namespace, key) 粒度加事务级 advisory lock，
// 把“读取 → 校验 → 写入”串行化（包括首次创建），避免两个并发请求同时通过冲突检查后互相覆盖。
// mutate 返回业务错误时整事务回滚；校验（白名单/行上限/配额）与取号仍复用同一套实现。
func MutateItem(
	ctx context.Context,
	userID, appID uint64,
	namespace, key string,
	mutate func(current json.RawMessage, exists bool) (json.RawMessage, error),
) (PutResult, error) {
	return MutateItemWithDB(db.DB, ctx, userID, appID, namespace, key, mutate)
}

// MutateItemWithDB 与 MutateItem 同一实现，但显式指定 DB 句柄：
// 供调用方已有会话/连接时与相关业务表共用同一数据源，避免全局 db.DB 与传入 gdb 分裂。
func MutateItemWithDB(
	gdb *gorm.DB,
	ctx context.Context,
	userID, appID uint64,
	namespace, key string,
	mutate func(current json.RawMessage, exists bool) (json.RawMessage, error),
) (PutResult, error) {
	if gdb == nil {
		return PutResult{}, errs.Internal
	}
	probe := PutItem{Namespace: namespace, Key: key, Value: json.RawMessage(`{}`)}
	if err := validateOne(probe); err != nil {
		return PutResult{}, err
	}
	quota := conf.System().Int(db.UserDataMaxBytesKey, db.UserDataMaxBytesDefault)
	var result PutResult
	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lockKey := itemLockKey(userID, appID, namespace, key)
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", lockKey).Error; err != nil {
			return err
		}
		var existing model.UserData
		found := true
		lookupErr := tx.Where(
			"user_id = ? AND app_id = ? AND namespace = ? AND item_key = ?",
			userID, appID, namespace, key,
		).First(&existing).Error
		switch {
		case errors.Is(lookupErr, gorm.ErrRecordNotFound):
			found = false
		case lookupErr != nil:
			return lookupErr
		}
		next, mutateErr := mutate(json.RawMessage(existing.Value), found)
		if mutateErr != nil {
			return mutateErr
		}
		if len(next) == 0 {
			return errs.InvalidParam
		}
		item := PutItem{Namespace: namespace, Key: key, Value: next}
		if err := validateOne(item); err != nil {
			return err
		}
		rev, revErr := nextRevision(tx, userID, appID)
		if revErr != nil {
			return revErr
		}
		now := time.Now()
		if found {
			if err := tx.Model(&model.UserData{}).Where("id = ?", existing.ID).Updates(map[string]any{
				"value":          model.JSON(next),
				"revision":       rev,
				"schema_version": existing.SchemaVersion,
				"updated_at":     now,
			}).Error; err != nil {
				return err
			}
		} else if err := tx.Create(&model.UserData{
			UserID:        userID,
			AppID:         appID,
			Namespace:     namespace,
			ItemKey:       key,
			SchemaVersion: defaultSchemaVersion,
			Revision:      rev,
			Value:         model.JSON(next),
			CreatedAt:     now,
			UpdatedAt:     now,
		}).Error; err != nil {
			return err
		}
		var used int64
		if err := tx.Raw(
			`SELECT COALESCE(SUM(octet_length(value::text)), 0) FROM user_data WHERE user_id = ? AND app_id = ?`,
			userID, appID,
		).Scan(&used).Error; err != nil {
			return err
		}
		if used > quota {
			return errs.UserDataQuotaExceeded
		}
		result = PutResult{Namespace: namespace, Key: key, Revision: rev}
		return nil
	})
	if err != nil {
		return PutResult{}, err
	}
	return result, nil
}

// itemLockKey 生成事务级 advisory lock 的 64 位键（FNV-1a）。
func itemLockKey(userID, appID uint64, namespace, key string) int64 {
	hash := fnv.New64a()
	_, _ = fmt.Fprintf(hash, "%d:%d:%s:%s", userID, appID, namespace, key)
	return int64(hash.Sum64())
}

// Put 写入一批用户数据（逐条 LWW，单条冲突不影响其它条）。
func Put(ctx context.Context, userID, appID uint64, items []PutItem) (int64, []PutResult, error) {
	if err := validate(items); err != nil {
		return 0, nil, err
	}
	quota := conf.System().Int(db.UserDataMaxBytesKey, db.UserDataMaxBytesDefault)
	results := make([]PutResult, 0, len(items))

	err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, item := range items {
			var existing model.UserData
			found := true
			lookupErr := tx.Where(
				"user_id = ? AND app_id = ? AND namespace = ? AND item_key = ?",
				userID, appID, item.Namespace, item.Key,
			).First(&existing).Error
			switch {
			case errors.Is(lookupErr, gorm.ErrRecordNotFound):
				found = false
			case lookupErr != nil:
				return lookupErr
			}

			// 冲突：服务端更新，返回服务端值让客户端决定「用云端 / 保留本地」。
			if found && item.BaseRevision > 0 && existing.Revision > item.BaseRevision {
				results = append(results, PutResult{
					Namespace: item.Namespace,
					Key:       item.Key,
					Revision:  existing.Revision,
					Conflict:  true,
					Value:     json.RawMessage(existing.Value),
				})
				continue
			}

			rev, revErr := nextRevision(tx, userID, appID)
			if revErr != nil {
				return revErr
			}
			schemaVersion := item.SchemaVersion
			if schemaVersion <= 0 {
				schemaVersion = defaultSchemaVersion
			}
			now := time.Now()
			if found {
				if err := tx.Model(&model.UserData{}).Where("id = ?", existing.ID).Updates(map[string]any{
					"value":          model.JSON(item.Value),
					"revision":       rev,
					"schema_version": schemaVersion,
					"updated_at":     now,
				}).Error; err != nil {
					return err
				}
			} else if err := tx.Create(&model.UserData{
				UserID:        userID,
				AppID:         appID,
				Namespace:     item.Namespace,
				ItemKey:       item.Key,
				SchemaVersion: schemaVersion,
				Revision:      rev,
				Value:         model.JSON(item.Value),
				CreatedAt:     now,
				UpdatedAt:     now,
			}).Error; err != nil {
				return err
			}
			results = append(results, PutResult{
				Namespace: item.Namespace,
				Key:       item.Key,
				Revision:  rev,
			})
		}

		// 配额按库内真实字节数汇总（jsonb::text 与入参长度不是同一个口径）。
		var used int64
		if err := tx.Raw(
			`SELECT COALESCE(SUM(octet_length(value::text)), 0) FROM user_data WHERE user_id = ? AND app_id = ?`,
			userID, appID,
		).Scan(&used).Error; err != nil {
			return err
		}
		if used > quota {
			return errs.UserDataQuotaExceeded
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	revision, err := clockRevision(ctx, userID, appID)
	return revision, results, err
}

// validate 做写前校验：白名单、key 形状、JSON 对象、单行尺寸。
//
// 全部前置拒绝（不进入事务）：这些失败与「哪一条成功哪一条失败」无关，
// 整单拒绝能让客户端拿到明确动作，而不是一份需要逐条对账的半成功结果。
func validate(items []PutItem) error {
	if len(items) == 0 {
		return errs.InvalidParam
	}
	for _, item := range items {
		if err := validateOne(item); err != nil {
			return err
		}
	}
	return nil
}

// validateOne 校验单个条目的命名空间白名单、key 形状、JSON 对象与行上限。
func validateOne(item PutItem) error {
	rule, ok := RuleOf(item.Namespace)
	if !ok {
		return errs.UserDataNamespaceInvalid
	}
	pattern, ok := keyPatterns[rule.Name]
	if !ok || !pattern.MatchString(item.Key) {
		return errs.UserDataKeyInvalid
	}
	if int64(len(item.Value)) > rule.MaxBytes {
		return errs.UserDataTooLarge
	}
	var object map[string]any
	if err := json.Unmarshal(item.Value, &object); err != nil || object == nil {
		return errs.InvalidParam
	}
	return nil
}

// nextRevision 在事务内取号：先 bump 再回读，保证同一用户的所有行版本单调递增。
func nextRevision(tx *gorm.DB, userID, appID uint64) (int64, error) {
	var revision int64
	err := tx.Raw(
		`INSERT INTO user_data_clock (user_id, app_id, revision) VALUES (?, ?, 1)
		 ON CONFLICT (user_id, app_id) DO UPDATE SET revision = user_data_clock.revision + 1
		 RETURNING revision`,
		userID, appID,
	).Scan(&revision).Error
	return revision, err
}

// clockRevision 读取用户当前同步版本（无记录时为 0）。
func clockRevision(ctx context.Context, userID, appID uint64) (int64, error) {
	var revision int64
	err := db.DB.WithContext(ctx).Raw(
		`SELECT COALESCE((SELECT revision FROM user_data_clock WHERE user_id = ? AND app_id = ?), 0)`,
		userID, appID,
	).Scan(&revision).Error
	return revision, err
}

// parseSince 解析查询参数中的游标（非法值按全量处理）。
func parseSince(raw string) int64 {
	if raw == "" {
		return 0
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0
	}
	return value
}
