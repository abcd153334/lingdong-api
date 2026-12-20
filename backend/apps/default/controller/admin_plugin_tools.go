package controller

import (
	"encoding/json"

	"github.com/gin-gonic/gin"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pluginrunner"
)

type canvasPluginToolCallReq struct {
	// UserID 是安装记录的归属用户：插件按用户安装，诊断必须指定跑谁的包。
	UserID    uint64          `json:"userId"`
	Tool      string          `json:"tool"`
	Args      json.RawMessage `json:"args"`
	TimeoutMs int             `json:"timeoutMs"`
}

// AdminCanvasPluginToolCall POST /admin/canvas-plugin-tools/:kind/:id/call
//
// 仅管理端诊断：验证 runner 端到端可用（加载 → 调用）。不暴露给用户面，
// 入口路径只由服务端安装记录计算，客户端不可传路径。
func AdminCanvasPluginToolCall(c *gin.Context) {
	if c.Param("kind") != dm.ContentKindTool {
		response.FailDef(c, errs.CanvasPluginNotFound)
		return
	}
	var req canvasPluginToolCallReq
	if err := c.ShouldBindJSON(&req); err != nil || req.UserID == 0 || req.Tool == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	sha, entryRel, err := service.ResolveCanvasPluginTool(
		c.Request.Context(), db.DB, req.UserID, c.Param("id"),
	)
	if err != nil {
		failCanvasPlugin(c, err)
		return
	}
	entryPath, err := pluginrunner.ContainerEntryPath(sha, entryRel)
	if err != nil {
		response.FailDef(c, errs.CanvasPluginPackageInvalid)
		return
	}
	cfg := pluginrunner.FromEnv()
	if !cfg.Enabled() {
		response.FailDef(c, errs.ServiceUnavailable)
		return
	}
	client := pluginrunner.New(cfg)
	tools, err := client.Load(c.Request.Context(), "tool:"+c.Param("id"), entryPath)
	if err != nil {
		response.FailDef(c, errs.ServiceUnavailable)
		return
	}
	found := false
	for _, tool := range tools {
		if tool.Name == req.Tool {
			found = true
			break
		}
	}
	if !found {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	result, err := client.Call(
		c.Request.Context(), "tool:"+c.Param("id"), entryPath, req.Tool, req.Args, req.TimeoutMs,
	)
	if err != nil {
		response.FailDef(c, errs.ServiceUnavailable)
		return
	}
	response.OK(c, gin.H{"content": result.Content, "details": result.Details})
}
