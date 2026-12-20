package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/sessionkey"
)

// SessionBilling 把统一任务内核接到现有两阶段计费服务（payer = 项目 owner）。
//
// billing.Service 自身管理事务与幂等；Freeze 使用 `canvas_task:<taskID>` 幂等键，
// 重建 Session 时使用 usages 行中的 user_id/key_id/frozen（唯一真相在账本行）。
type SessionBilling struct {
	DB *gorm.DB
}

func NewSessionBilling(gdb *gorm.DB) *SessionBilling { return &SessionBilling{DB: gdb} }

func (b *SessionBilling) Freeze(ctx context.Context, in FreezeRequest) (string, error) {
	if b == nil || b.DB == nil {
		return "", errs.Internal.WithMessage("计费服务不可用")
	}
	payerID := in.PayerID
	if payerID == 0 {
		payerID = in.OwnerID
	}
	key, err := sessionkey.Ensure(ctx, payerID)
	if err != nil {
		return "", errs.Internal.WithMessage("无法建立计费会话密钥")
	}
	var snap billing.Snapshot
	if in.Snapshot != nil {
		raw, jerr := json.Marshal(in.Snapshot)
		if jerr == nil {
			_ = json.Unmarshal(raw, &snap)
		}
	}
	sess, err := billing.New(b.DB).Freeze(ctx, billing.FreezeInput{
		UserID:            payerID,
		KeyID:             key.ID,
		Model:             snap.ModelID,
		Modality:          in.Modality,
		RequestID:         in.TaskID,
		Snapshot:          snap,
		Amount:            in.AmountMicro,
		IdemKey:           in.IdemKey,
		IdemScope:         "canvas_task",
		CallKind:          billing.CallKindAsync,
		ProjectID:         in.ProjectID,
		ActorUserID:       in.ActorUserID,
		CanvasOperationID: in.TaskID,
	})
	if err != nil {
		var replay *billing.ErrIdemReplay
		if errors.As(err, &replay) {
			return strconv.FormatUint(replay.UsageID, 10), nil
		}
		if errors.Is(err, billing.ErrInsufficientQuota) ||
			errors.Is(err, billing.ErrKeyLimitBalanceCap) ||
			errors.Is(err, billing.ErrBalanceLimitExceeded) ||
			errors.Is(err, billing.ErrInvalidAmount) {
			return "", errs.InsufficientBalance
		}
		return "", errs.Internal.WithMessage("任务预扣计费失败")
	}
	return strconv.FormatUint(sess.UsageID, 10), nil
}

func (b *SessionBilling) loadSession(ref string) (*billing.Session, error) {
	usageID, err := strconv.ParseUint(ref, 10, 64)
	if err != nil || usageID == 0 {
		return nil, errs.CanvasTaskInvalid.WithMessage("计费引用非法")
	}
	var usage model.Usage
	if err := b.DB.First(&usage, usageID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, billing.ErrUsageGone
		}
		return nil, err
	}
	return &billing.Session{
		UsageID: usage.ID,
		UserID:  usage.UserID,
		KeyID:   usage.KeyID,
		Frozen:  usage.Frozen,
	}, nil
}

// Settle 按冻结额结算（金额由任务创建时快照决定）；已结算视为成功（幂等）。
//
// 音乐（per_clip）按实际交付的音频产物条数结算：冻结期按上限冻结，交付可能少于上限；
// 其余类型按创建时锁定的冻结额结算（内核在创建时已按快照精确报价，执行器无实测用量）。
func (b *SessionBilling) Settle(ctx context.Context, billingRef string, _ int64) error {
	if billingRef == "" {
		return nil
	}
	sess, err := b.loadSession(billingRef)
	if err != nil {
		if errors.Is(err, billing.ErrUsageGone) {
			return nil
		}
		return err
	}
	in := billing.SettleInput{
		StatusCode:  200,
		CallKind:    billing.CallKindAsync,
		UsageSource: "estimated",
	}
	if usage, uerr := b.usageOf(sess.UsageID); uerr == nil && usage.Modality == "music" {
		if clips := b.musicClipCount(billingRef); clips > 0 {
			in.Usage = billing.Usage{ImageN: clips}
		}
	}
	if in.Usage.ImageN == 0 {
		fixed := sess.Frozen
		in.FixedCharge = &fixed
	}
	_, err = billing.New(b.DB).Settle(ctx, sess, in)
	if err != nil {
		if errors.Is(err, billing.ErrSessionClosed) || errors.Is(err, billing.ErrAlreadySettled) {
			return nil
		}
		return err
	}
	return nil
}

func (b *SessionBilling) usageOf(usageID uint64) (*model.Usage, error) {
	var usage model.Usage
	if err := b.DB.Select("id", "modality").First(&usage, usageID).Error; err != nil {
		return nil, err
	}
	return &usage, nil
}

// musicClipCount 统计任务实际交付的音频产物条数（per_clip 结算依据）。
func (b *SessionBilling) musicClipCount(billingRef string) int64 {
	var task model.CanvasTask
	if err := b.DB.Select("result_artifacts").Where("billing_ref = ?", billingRef).First(&task).Error; err != nil {
		return 0
	}
	var items []struct {
		MediaType string `json:"mediaType"`
		MimeType  string `json:"mimeType"`
	}
	if err := json.Unmarshal(task.ResultArtifacts, &items); err != nil {
		return 0
	}
	var n int64
	for _, item := range items {
		if item.MediaType == "audio" || strings.HasPrefix(item.MimeType, "audio/") {
			n++
		}
	}
	return n
}

// Refund 释放冻结额（失败/取消/超时）；已释放/已结算视为幂等成功。
func (b *SessionBilling) Refund(ctx context.Context, billingRef, reason string) error {
	if billingRef == "" {
		return nil
	}
	sess, err := b.loadSession(billingRef)
	if err != nil {
		if errors.Is(err, billing.ErrUsageGone) {
			return nil
		}
		return err
	}
	if err := billing.New(b.DB).Release(ctx, sess, billing.SettleInput{
		StatusCode: 500,
		ErrorMsg:   reason,
		CallKind:   billing.CallKindAsync,
	}); err != nil {
		if errors.Is(err, billing.ErrSessionClosed) || errors.Is(err, billing.ErrAlreadySettled) {
			return nil
		}
		return err
	}
	return nil
}
