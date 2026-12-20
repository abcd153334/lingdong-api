package worker

import (
	"context"
	"time"
)

// 统一任务内核（canvas_tasks）派发/回收回调：由 canvasapi 在注册路由时注入。
//
// 与画布媒体队列同理用回调而非直接 import canvasapi，避免 worker ↔ canvasapi 包循环。
var (
	canvasTaskKickFn func(context.Context)
	canvasTaskReapFn func(context.Context)
)

// RegisterCanvasTaskHooks 注入统一任务内核的派发与回收入口（幂等）。
func RegisterCanvasTaskHooks(kick, reap func(context.Context)) {
	if kick != nil {
		canvasTaskKickFn = kick
	}
	if reap != nil {
		canvasTaskReapFn = reap
	}
}

// CanvasTaskDispatchJob 每秒尝试派发排队中的统一任务。
type CanvasTaskDispatchJob struct{}

func NewCanvasTaskDispatchJob() *CanvasTaskDispatchJob { return &CanvasTaskDispatchJob{} }

func (*CanvasTaskDispatchJob) Name() string { return "canvas_task_dispatch" }

func (*CanvasTaskDispatchJob) Interval() time.Duration { return time.Second }

func (*CanvasTaskDispatchJob) Run(ctx context.Context) error {
	if canvasTaskKickFn != nil {
		canvasTaskKickFn(ctx)
	}
	return nil
}

// CanvasTaskReapJob 每 20 秒回收过期租约，把执行器崩溃遗留的任务退回队列。
type CanvasTaskReapJob struct{}

func NewCanvasTaskReapJob() *CanvasTaskReapJob { return &CanvasTaskReapJob{} }

func (*CanvasTaskReapJob) Name() string { return "canvas_task_reap" }

func (*CanvasTaskReapJob) Interval() time.Duration { return 20 * time.Second }

func (*CanvasTaskReapJob) Run(ctx context.Context) error {
	if canvasTaskReapFn != nil {
		canvasTaskReapFn(ctx)
	}
	return nil
}