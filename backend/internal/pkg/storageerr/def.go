// Package storageerr 把 storage 包的错误哨兵映射为对外错误定义。
//
// 这是唯一的映射点：controller 只消费 Def，不再各自判断 storage.ErrXxx，
// 避免同一错误在不同接口返回不同状态码（例如对象缺失被当成 503 或 500）。
package storageerr

import (
	"context"
	"errors"

	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/storage"
)

// Def 返回 err 对应的对外错误定义。ok=false 表示不是已知存储错误，
// 调用方应按自己的兜底规则处理（通常是 500 并记录日志）。
func Def(err error) (errs.Def, bool) {
	if err == nil {
		return errs.Def{}, false
	}
	switch {
	case errors.Is(err, storage.ErrObjectNotFound):
		// 对象不存在是确定的 404，不是「存储抖动」：503 会让客户端无限重试并掩盖数据缺失。
		return errs.FileNotFound, true
	case errors.Is(err, storage.ErrRangeNotSatisfiable):
		return errs.RangeNotSatisfiable, true
	case errors.Is(err, storage.ErrNotConfigured):
		return errs.StorageNotConfigured, true
	case errors.Is(err, storage.ErrBackendGone),
		errors.Is(err, storage.ErrBackendMissing),
		errors.Is(err, storage.ErrBucketMissing):
		return errs.StorageBackendMissing, true
	case errors.Is(err, storage.ErrUnavailable),
		errors.Is(err, storage.ErrTimeout),
		errors.Is(err, storage.ErrObjectReadTimeout),
		errors.Is(err, context.DeadlineExceeded):
		return errs.StorageUnavailable, true
	}
	return errs.Def{}, false
}
