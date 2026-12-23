package webauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/session"
)

const (
	// ClientID 是独立 Web 应用唯一公开客户端标识（无 client secret，PKCE 保护）。
	ClientID = "lingdong-web"
	// CodePrefix / TokenPrefix 与会话票、API KEY 形态隔离，鉴权层按前缀无歧义分流。
	CodePrefix  = "ldc_"
	TokenPrefix = "lda_"
	CodeTTL     = 60 * time.Second
)

func IsToken(s string) bool { return strings.HasPrefix(s, TokenPrefix) }

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randomToken(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func cleanup(gdb *gorm.DB, now time.Time) {
	cutoff := now.Add(-24 * time.Hour)
	_ = gdb.Where("expires_at < ?", cutoff).Delete(&model.WebOAuthCode{}).Error
	_ = gdb.Where("expires_at < ?", cutoff).Delete(&model.WebAccessToken{}).Error
}

// IssueCode 生成一次性授权码（已由 authorize 完成登录态/PKCE/redirect 参数校验）。
func IssueCode(ctx context.Context, gdb *gorm.DB, uid, sessionID uint64, redirectURI, challenge string) (string, error) {
	code, err := randomToken(CodePrefix)
	if err != nil {
		return "", errs.AuthUnavailable
	}
	now := time.Now()
	cleanup(gdb, now)
	row := model.WebOAuthCode{
		CodeHash:      hashSecret(code),
		UID:           uid,
		SessionID:     sessionID,
		RedirectURI:   redirectURI,
		CodeChallenge: challenge,
		ExpiresAt:     now.Add(CodeTTL),
		CreatedAt:     now,
	}
	if err := gdb.WithContext(ctx).Create(&row).Error; err != nil {
		return "", errs.AuthUnavailable
	}
	return code, nil
}

// ExchangeCode 校验 PKCE/redirect/一次性，并签发绑定会话的不透明访问令牌。
func ExchangeCode(ctx context.Context, gdb *gorm.DB, code, verifier, redirectURI string) (string, *model.WebAccessToken, error) {
	code = strings.TrimSpace(code)
	verifier = strings.TrimSpace(verifier)
	if code == "" || verifier == "" || len(verifier) > 256 {
		return "", nil, errs.InvalidParam
	}
	var row model.WebOAuthCode
	if err := gdb.WithContext(ctx).Where("code_hash = ?", hashSecret(code)).First(&row).Error; err != nil {
		return "", nil, errs.InvalidParam
	}
	now := time.Now()
	if row.ConsumedAt != nil || !row.ExpiresAt.After(now) || row.RedirectURI != redirectURI {
		return "", nil, errs.InvalidParam
	}
	got := pkceS256(verifier)
	if len(got) != len(row.CodeChallenge) || subtle.ConstantTimeCompare([]byte(got), []byte(row.CodeChallenge)) != 1 {
		return "", nil, errs.InvalidParam
	}
	res := gdb.WithContext(ctx).Model(&model.WebOAuthCode{}).
		Where("id = ? AND consumed_at IS NULL", row.ID).
		Update("consumed_at", now)
	if res.Error != nil || res.RowsAffected != 1 {
		return "", nil, errs.InvalidParam
	}
	sessRow, err := session.New(gdb).LookupActive(ctx, row.SessionID)
	if err != nil || sessRow.UID != row.UID {
		return "", nil, errs.SessionExpired
	}
	token, err := randomToken(TokenPrefix)
	if err != nil {
		return "", nil, errs.AuthUnavailable
	}
	tok := model.WebAccessToken{
		TokenHash: hashSecret(token),
		UID:       row.UID,
		SessionID: row.SessionID,
		ExpiresAt: sessRow.ExpiresAt,
		CreatedAt: now,
	}
	if err := gdb.WithContext(ctx).Create(&tok).Error; err != nil {
		return "", nil, errs.AuthUnavailable
	}
	return token, &tok, nil
}

// Authenticate 校验 Web 访问令牌并回溯底层会话是否仍有效（撤销/空闲/过期即时生效）。
func Authenticate(ctx context.Context, gdb *gorm.DB, token string) (*model.WebAccessToken, *model.UserSession, error) {
	if !IsToken(token) {
		return nil, nil, errs.Unauthorized
	}
	var tok model.WebAccessToken
	if err := gdb.WithContext(ctx).Where("token_hash = ?", hashSecret(token)).First(&tok).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, errs.SessionExpired
		}
		return nil, nil, err
	}
	if tok.RevokedAt != nil || !tok.ExpiresAt.After(time.Now()) {
		return nil, nil, errs.SessionExpired
	}
	sess, err := session.New(gdb).LookupActive(ctx, tok.SessionID)
	if err != nil {
		return nil, nil, err
	}
	if sess.UID != tok.UID {
		return nil, nil, errs.SessionExpired
	}
	return &tok, sess, nil
}

// RevokeByToken 撤销单条访问令牌；空 token/未知 token 幂等成功（登出语义）。
func RevokeByToken(ctx context.Context, gdb *gorm.DB, token string) error {
	if !IsToken(token) {
		return nil
	}
	return gdb.WithContext(ctx).Model(&model.WebAccessToken{}).
		Where("token_hash = ? AND revoked_at IS NULL", hashSecret(token)).
		Update("revoked_at", time.Now()).Error
}

// RevokeBySession 撤销某会话关联的全部 Web 访问令牌（登出/改密/撤销会话时调用）。
func RevokeBySession(ctx context.Context, gdb *gorm.DB, sessionID uint64) error {
	if sessionID == 0 {
		return nil
	}
	return gdb.WithContext(ctx).Model(&model.WebAccessToken{}).
		Where("session_id = ? AND revoked_at IS NULL", sessionID).
		Update("revoked_at", time.Now()).Error
}
