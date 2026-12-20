package canvasjob

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

// 租约与作业时长上限（统一任务内核与本地模型共用口径）。
const (
	LeaseTTL = 60 * time.Second
	// LocalModelJobMaxDuration 是单个本地模型任务的硬时长上限。
	LocalModelJobMaxDuration = 10 * time.Minute
	// FfmpegJobMaxDuration 是 ffmpeg 任务的服务端兜底上限。
	// worker 侧 30 分钟主超时；服务端 35 分钟只处理「worker 失联但租约仍被续」的极端情况。
	FfmpegJobMaxDuration = 35 * time.Minute
	// FfmpegUserRunningCap 是单用户同时运行的 ffmpeg 任务上限（全平台）。
	FfmpegUserRunningCap = 2
)

// Register 注册/刷新执行节点（按 id upsert）。
//
// 心跳与注册共用一个入口：worker 每 15s 调一次，顺带更新 inflight，
// 避免「注册表」与「心跳表」两份数据。
func Register(ctx context.Context, db *gorm.DB, inst model.CanvasWorkerInstance) error {
	if strings.TrimSpace(inst.ID) == "" || strings.TrimSpace(inst.Addr) == "" {
		return errors.New("canvasjob: 实例 id/addr 必填")
	}
	inst.LastSeen = time.Now()
	return db.WithContext(ctx).Save(&inst).Error
}

// RunTokenActive 判断 run token 是否仍然有效：签发它的任务必须还在排队/运行。
//
// 令牌本身无状态，吊销只能在**使用点**做：任务一旦进入终态（succeeded/failed/canceled），
// 旧实例手里的令牌立刻失效，不会再替已结束的 run 调用模型（终态即失效）。
func RunTokenActive(ctx context.Context, db *gorm.DB, claims *RunClaims) (bool, error) {
	if claims == nil || claims.TaskID == "" {
		return false, nil
	}
	var n int64
	if err := db.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("id = ? AND project_id = ? AND status IN ?", claims.TaskID, claims.ProjectID,
			[]string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}).
		Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}
