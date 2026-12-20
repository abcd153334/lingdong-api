package worker

import (
	"context"
	"time"

	"go.uber.org/zap"

	"lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/logger"
)

// canvasPluginGCInterval 是插件包对象清理节拍（一天一次）。
//
// 对象目录按 sha256 全局共享，只有“没有任何安装记录引用且超过 24h”才会删；
// 暂存目录由 resolve/commit 的 10 分钟 TTL 兜底，这里一并清理。
const canvasPluginGCInterval = 24 * time.Hour

// CanvasPluginGCJob 清理画布插件包对象目录与过期暂存。
type CanvasPluginGCJob struct{}

func NewCanvasPluginGCJob() *CanvasPluginGCJob { return &CanvasPluginGCJob{} }

func (*CanvasPluginGCJob) Name() string { return "canvas_plugin_gc" }

func (*CanvasPluginGCJob) Interval() time.Duration { return canvasPluginGCInterval }

func (*CanvasPluginGCJob) Run(ctx context.Context) error {
	gdb := db.DB
	if gdb == nil {
		return nil
	}
	if err := service.GCCanvasPlugins(gdb.WithContext(ctx)); err != nil {
		// 清理失败只告警：残留目录只占磁盘，不影响安装与入口读取。
		logger.L().Warn("画布插件包清理失败（下次重试）", zap.Error(err))
	}
	return nil
}
