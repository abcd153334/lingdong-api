package storage

import (
	"context"
	"errors"
)

// ComposePart 是服务端合并的一个源对象（必须位于同一后端/桶）。
type ComposePart struct {
	Ref  Ref
	Size int64
}

// Composer 是可选能力：把同一后端内的多个已有对象在服务端合并成一个新对象，
// 数据不经过本机流量（OSS UploadPartCopy / 本地文件拼接）。
//
// 刻意不并入 Store：不支持的驱动（s3/cos 等）保持回退旧合并路径。
type Composer interface {
	Compose(ctx context.Context, destKey, contentType string, parts []ComposePart) error
}

// 合并能力内部回退信号：只由 works service 消化并回退旧合并路径，禁止透传到 controller。
var (
	ErrComposeUnsupported = errors.New("storage: 后端不支持对象合并")
	ErrComposeMismatch    = errors.New("storage: 合并分片与当前存储后端不一致")
)

const (
	// composeMinPartBytes 取主流云厂商分片下限的最大值（S3 5MiB），
	// 只有满片（8MiB 上传分片）才参与合并，末片可小。
	composeMinPartBytes int64 = 5 << 20
	composeMaxParts           = 10000
)

// ComposeActive 在当前激活后端上执行服务端合并。
//
// 不满足条件（片数、片大小、跨后端/桶、目标 key 冲突、后端未实现 Composer）时返回
// ErrComposeUnsupported / ErrComposeMismatch，调用方按约定回退旧合并路径；
// 真正开始合并后的错误（网络/权限/取消）原样返回。
func ComposeActive(ctx context.Context, destKey, contentType string, parts []ComposePart) (Ref, error) {
	if len(parts) < 2 || len(parts) > composeMaxParts || destKey == "" {
		return Ref{}, ErrComposeUnsupported
	}
	for i, part := range parts {
		if part.Size <= 0 || part.Ref.Key == "" || part.Ref.Key == destKey {
			return Ref{}, ErrComposeUnsupported
		}
		if i < len(parts)-1 && part.Size < composeMinPartBytes {
			return Ref{}, ErrComposeUnsupported
		}
	}
	st, err := Active()
	if err != nil {
		return Ref{}, err
	}
	composer, ok := st.(Composer)
	if !ok {
		return Ref{}, ErrComposeUnsupported
	}
	for _, part := range parts {
		if part.Ref.Backend != st.Name() || part.Ref.Bucket != st.Bucket() {
			return Ref{}, ErrComposeMismatch
		}
	}
	if err := composer.Compose(ctx, destKey, contentType, parts); err != nil {
		return Ref{}, err
	}
	return Ref{Backend: st.Name(), Bucket: st.Bucket(), Key: destKey}, nil
}
