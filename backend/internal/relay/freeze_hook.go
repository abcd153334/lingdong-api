package relay

import "context"

type afterFreezeKey struct{}

// WithAfterFreeze 注册「计费冻结成功之后」的一次性回调。
//
// 画布 /chat 用它把配额串行锁的释放点推迟到 relay 真正完成 Freeze 之后：
// 锁只需覆盖「配额校验 → 冻结建 pending usage」这一段，不能覆盖整个上游生成。
func WithAfterFreeze(ctx context.Context, fn func()) context.Context {
	if ctx == nil || fn == nil {
		return ctx
	}
	return context.WithValue(ctx, afterFreezeKey{}, fn)
}

func runAfterFreeze(ctx context.Context) {
	if ctx == nil {
		return
	}
	if fn, ok := ctx.Value(afterFreezeKey{}).(func()); ok && fn != nil {
		fn()
	}
}
