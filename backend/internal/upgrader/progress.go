package upgrader

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
	"lingdong-api/internal/pkg/logger"
)

// ProgressReporter 由执行器写入 release_update_jobs 的进度（原始 0-100 刻度）。
// 通过 context 传递，不修改 Platform 接口、不把可变状态放到共享 Params。
type ProgressReporter func(raw int16, step, message string)

type progressReporterKey struct{}

func withProgressReporter(ctx context.Context, fn ProgressReporter) context.Context {
	return context.WithValue(ctx, progressReporterKey{}, fn)
}

// reportProgress 向当前上下文绑定的 reporter 上报进度；没有 reporter 时静默忽略。
func reportProgress(ctx context.Context, raw int16, step, message string) {
	if ctx == nil {
		return
	}
	if fn, ok := ctx.Value(progressReporterKey{}).(ProgressReporter); ok && fn != nil {
		fn(raw, step, message)
	}
}

type progressEvent struct {
	raw     int16
	step    string
	message string
}

// progressWriter 把高频进度回调收敛为每秒最多一次数据库写入。
// 下载/拉镜像回调只更新内存最新事件，绝不阻塞主流程；写库失败只告警。
type progressWriter struct {
	write func(ctx context.Context, ev progressEvent)

	mu     sync.Mutex
	latest *progressEvent
	dirty  bool

	stopCh chan struct{}
	doneCh chan struct{}
	once   sync.Once
}

func newProgressWriter(write func(ctx context.Context, ev progressEvent)) *progressWriter {
	w := &progressWriter{
		write:  write,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	go w.loop()
	return w
}

func (w *progressWriter) loop() {
	defer close(w.doneCh)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-w.stopCh:
			return
		case <-ticker.C:
			w.flushOnce()
		}
	}
}

func (w *progressWriter) Report(raw int16, step, message string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// 同一子步骤内不允许进度回退（乱序回调/重复上报都不该让进度条倒退）。
	// 切换子步骤（如预拉失败回退本地构建）允许更新 step/message，但 raw 不回退。
	if w.latest != nil && raw < w.latest.raw {
		if step == w.latest.step {
			return
		}
		raw = w.latest.raw
	}
	w.latest = &progressEvent{raw: raw, step: step, message: message}
	w.dirty = true
}

func (w *progressWriter) flushOnce() {
	w.mu.Lock()
	if !w.dirty || w.latest == nil {
		w.mu.Unlock()
		return
	}
	ev := *w.latest
	w.dirty = false
	w.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), dbOpTimeout)
	defer cancel()
	w.write(ctx, ev)
}

// Stop 停止后台写入并把最后一条事件同步刷出（使用独立 ctx，不受 Prepare 超时影响）。
func (w *progressWriter) Stop() {
	w.once.Do(func() {
		close(w.stopCh)
		<-w.doneCh
		w.flushOnce()
	})
}

// formatBytes 把字节数格式化为适合进度的短文本。
func formatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTP"[exp])
}

func logProgressWriteError(err error) {
	if err != nil {
		logger.L().Warn("写入更新进度失败（不阻断更新）", zap.Error(err))
	}
}
