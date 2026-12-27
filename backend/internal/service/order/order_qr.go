package order

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/payment"
)

// qrResolveGroup 合并同一进程内对同一订单的并发二维码解析。
// 跨实例最多各自解析一次（幂等），DB 条件回写保证最终只有一份结果。
var qrResolveGroup singleflight.Group

// qrPayloadFor 返回订单二维码载荷：优先读 orders.qr_payload 缓存，未命中解析一次并回写。
//
// 缓存是唯一真相源（不放 Redis）：二维码载荷由 qr_ref 决定且不可变，
// 解析失败不写缓存，下次请求可重新解析。
func (s *Service) qrPayloadFor(ctx context.Context, o *model.Order) (*payment.QRPayload, error) {
	if o.QRRef == "" {
		return &payment.QRPayload{Mode: payment.QRModeNone}, nil
	}
	if p := decodeStoredQRPayload(o.QRPayload); p != nil {
		return p, nil
	}
	key := fmt.Sprintf("qr:%d", o.ID)
	v, err, _ := qrResolveGroup.Do(key, func() (any, error) {
		// 解析不跟随首个调用方的取消：它断开后其余等待者仍应拿到结果。
		resolveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), qrResolveTimeout)
		defer cancel()

		// 双检：等 singleflight 期间可能已被同进程其他请求写好，同时取最新列值。
		cur := o
		var fresh model.Order
		if derr := s.db.WithContext(resolveCtx).Select("id", "qr_ref", "pay_protocol", "qr_payload").
			First(&fresh, o.ID).Error; derr == nil {
			if p := decodeStoredQRPayload(fresh.QRPayload); p != nil {
				return p, nil
			}
			cur = &fresh
		}
		payload, rerr := payment.ResolveQRFor(resolveCtx, payment.Protocol(cur.PayProtocol), cur.QRRef)
		if rerr != nil {
			return nil, rerr
		}
		raw, merr := json.Marshal(payload)
		if merr == nil {
			if uerr := s.db.WithContext(resolveCtx).Model(&model.Order{}).
				Where("id = ? AND (qr_payload IS NULL OR qr_payload::text = 'null')", cur.ID).
				Update("qr_payload", gorm.Expr("?::jsonb", string(raw))).Error; uerr != nil {
				// 缓存写失败不影响本次返回；下次请求重试解析（幂等）。
				logger.L().Warn("缓存二维码载荷失败", zap.Uint64("order_id", cur.ID), zap.Error(uerr))
			}
		}
		return payload, nil
	})
	if err != nil {
		return nil, err
	}
	p, ok := v.(*payment.QRPayload)
	if !ok || p == nil {
		return nil, errors.New("order: 二维码解析结果异常")
	}
	return p, nil
}

// decodeStoredQRPayload 反序列化已缓存载荷；空/NULL/损坏一律视为未命中。
func decodeStoredQRPayload(raw model.JSON) *payment.QRPayload {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var p payment.QRPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.Mode == "" {
		return nil
	}
	return &p
}

// qrErrDef 把取码错误映射为对外错误定义：
// 地址非法/被守卫拒绝 = 410（重试无用）；其余暂时不可用 = 503（可重试）。
func qrErrDef(err error) errs.Def {
	if errors.Is(err, payment.ErrQRBlocked) {
		return errs.PayQRUnavailable
	}
	return errs.PayGatewayUnavailable
}
