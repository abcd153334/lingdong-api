package model

import "time"

// WebOAuthCode 是 Web 独立应用 OAuth 授权码（一次性、短时效、绑定 PKCE 与会话）。
type WebOAuthCode struct {
	ID            uint64    `gorm:"primaryKey"`
	CodeHash      string    `gorm:"size:64;uniqueIndex"`
	UID           uint64    `gorm:"index"`
	SessionID     uint64    `gorm:"index"`
	RedirectURI   string    `gorm:"size:512"`
	CodeChallenge string    `gorm:"size:128"`
	ExpiresAt     time.Time `gorm:"index"`
	ConsumedAt    *time.Time
	CreatedAt     time.Time
}

func (WebOAuthCode) TableName() string { return "web_oauth_codes" }

// WebAccessToken 是 Web 独立应用的不透明访问令牌（lda_），绑定 API 会话，
// 生命周期随底层会话；不放 user_sessions，不污染设备列表/会话上限。
type WebAccessToken struct {
	ID        uint64    `gorm:"primaryKey"`
	TokenHash string    `gorm:"size:64;uniqueIndex"`
	UID       uint64    `gorm:"index"`
	SessionID uint64    `gorm:"index"`
	ExpiresAt time.Time `gorm:"index"`
	RevokedAt *time.Time
	CreatedAt time.Time
}

func (WebAccessToken) TableName() string { return "web_access_tokens" }
