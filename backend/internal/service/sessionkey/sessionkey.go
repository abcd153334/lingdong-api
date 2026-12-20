// Package sessionkey 提供**会话计费密钥**：Web 画布的生成请求由会话（Cookie/Bearer）
// 鉴权，但平台计费只认 api_keys 行。本包为每个用户懒创建一把隐藏的
// `kind='session'` 密钥，仅用于服务端内部调用 relay。
//
// 安全边界：
//   - 明文只在创建瞬间生成，随后只存密文与哈希；任何接口都不返回它；
//   - `ListKeys` 只列 `kind='user'`，这类密钥对用户不可见、不能管理；
//   - 不计入用户密钥数量上限（上限只统计 kind='user'）。
package sessionkey

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/apikey"
)

// KeyKindSession 是会话计费密钥的类型（只用于服务端内部）。
const KeyKindSession = "session"

// Ensure 返回该用户的会话密钥（不存在则创建）。
func Ensure(ctx context.Context, userID uint64) (*model.APIKey, error) {
	var key model.APIKey
	err := db.DB.WithContext(ctx).
		Where("user_id = ? AND kind = ? AND deleted_at IS NULL", userID, KeyKindSession).
		Order("id ASC").
		First(&key).Error
	if err == nil {
		return &key, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	plain, hash, prefix, err := apikey.Generate()
	if err != nil {
		return nil, err
	}
	cipherText, err := apikey.Encrypt(plain)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	key = model.APIKey{
		UserID:              userID,
		AppID:               0,
		Kind:                KeyKindSession,
		KeyCipher:           cipherText,
		KeyHash:             hash,
		KeyPrefix:           prefix,
		Name:                "Web 会话",
		Status:              1,
		AllowUserQuotaQuery: true,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if err := db.DB.WithContext(ctx).Create(&key).Error; err != nil {
		// 并发创建：回读已存在的那把（随机 key_hash 不会冲突，但用户可能刚被另一个请求创建）。
		var existing model.APIKey
		if readErr := db.DB.WithContext(ctx).
			Where("user_id = ? AND kind = ? AND deleted_at IS NULL", userID, KeyKindSession).
			Order("id ASC").
			First(&existing).Error; readErr == nil {
			return &existing, nil
		}
		return nil, err
	}
	return &key, nil
}
