package tasks

import (
	"time"

	"lingdong-api/internal/model"
)

// KindPolicy 是统一任务内核的 kind 策略（单一真相：重试、租约、并发、停止语义）。
type KindPolicy struct {
	// Runner 执行宿主：server（服务端 goroutine）/ worker（外部执行节点）。
	Runner string
	// Retryable 租约过期/可重试失败后是否重新入队（previz 禁止自动重跑）。
	Retryable bool
	MaxAttempts int
	// Lease 任务租约时长（0 使用服务默认值）。
	Lease time.Duration
	// StopSupported 是否支持取消/停止（心跳返回 canvas_task_canceled）。
	StopSupported bool
	// MaxConcurrentPerUser / MaxConcurrentPerProject 并发上限（0 表示不限制）。
	MaxConcurrentPerUser    int
	MaxConcurrentPerProject int
	// MaxDuration 任务最长执行时长（0 表示不限制）。
	MaxDuration time.Duration
	// Billing 计费口径：freeze（冻结→结算）或 none（零计费）。
	Billing string
}

const (
	KindRunnerServer = "server"
	KindRunnerWorker = "worker"
	BillingFreeze    = "freeze"
	BillingNone      = "none"
)

// kindPolicies 是全部 6 类画布任务的策略表（与总方案 §6/§9 对齐）。
var kindPolicies = map[string]KindPolicy{
	model.CanvasTaskKindMediaGeneration: {
		Runner: KindRunnerServer, Retryable: true, MaxAttempts: 3,
		Lease: 2 * time.Minute, StopSupported: true, Billing: BillingFreeze,
	},
	model.CanvasTaskKindAgentRun: {
		Runner: KindRunnerWorker, Retryable: false, MaxAttempts: 1,
		Lease: 2 * time.Minute, StopSupported: true, Billing: BillingNone,
	},
	model.CanvasTaskKindPrevizRun: {
		Runner: KindRunnerWorker, Retryable: false, MaxAttempts: 1,
		Lease: 2 * time.Minute, StopSupported: true, Billing: BillingNone,
	},
	model.CanvasTaskKindFFmpeg: {
		Runner: KindRunnerWorker, Retryable: true, MaxAttempts: 3,
		Lease: 2 * time.Minute, StopSupported: true, MaxDuration: 35 * time.Minute,
		MaxConcurrentPerUser: 16, Billing: BillingNone,
	},
	model.CanvasTaskKindLocalModel: {
		Runner: KindRunnerWorker, Retryable: true, MaxAttempts: 3,
		Lease: 2 * time.Minute, StopSupported: true, MaxDuration: 10 * time.Minute,
		MaxConcurrentPerUser: 3, Billing: BillingNone,
	},
	model.CanvasTaskKindKiln: {
		Runner: KindRunnerWorker, Retryable: true, MaxAttempts: 3,
		Lease: 2 * time.Minute, StopSupported: true, MaxDuration: 90 * time.Second,
		MaxConcurrentPerUser: 2, MaxConcurrentPerProject: 1, Billing: BillingNone,
	},
}

// PolicyOf 返回 kind 策略；未知 kind 返回保守默认（不重试、单次）。
func PolicyOf(kind string) KindPolicy {
	if p, ok := kindPolicies[kind]; ok {
		return p
	}
	return KindPolicy{Runner: KindRunnerWorker, Retryable: false, MaxAttempts: 1, Billing: BillingNone}
}

// PolicyMap 返回策略表副本（测试/文档用）。
func PolicyMap() map[string]KindPolicy {
	out := make(map[string]KindPolicy, len(kindPolicies))
	for k, v := range kindPolicies {
		out[k] = v
	}
	return out
}
