package controller

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// RegisterCanvasPlugins 把插件分发接口挂到画布用户分组。
//
// 路径刻意避开 `/plugins`：声明式插件系统已下线，服务端有路径级守卫
// （router/app_public_test.go），新系统用 `/plugin-catalog` 与
// `/plugin-packages` 表达“内容包分发”，不复用旧前缀。
func RegisterCanvasPlugins(rg *gin.RouterGroup) {
	rg.GET("/plugin-catalog", CanvasPluginCatalog)
	rg.POST("/plugin-packages/resolve", CanvasPluginResolve)
	rg.POST("/plugin-packages/upload", CanvasPluginUpload)
	rg.POST("/plugin-packages/commit", CanvasPluginCommit)
	rg.POST("/plugin-packages/discard", CanvasPluginDiscard)
	rg.GET("/plugin-packages/:kind/:id/entry", CanvasPluginEntry)
	rg.DELETE("/plugin-packages/:kind/:id", CanvasPluginRemove)
}

// CanvasPluginCatalog GET /plugin-catalog —— 当前用户已安装的第三方插件。
func CanvasPluginCatalog(c *gin.Context) {
	userID := c.GetUint64("user_id")
	items, err := service.ListCanvasPlugins(c.Request.Context(), db.DB, userID)
	if err != nil {
		failCanvasPlugin(c, err)
		return
	}
	out := make([]gin.H, 0, len(items))
	for _, item := range items {
		out = append(out, gin.H{
			"key": item.Key, "kind": item.Kind, "id": item.ID, "name": item.Name,
			"displayName": item.DisplayName, "version": item.Version,
			"description": item.Description, "author": item.Author,
			"sha256": item.Sha256, "executable": item.Executable,
			"entryUrl": item.EntryURL, "icon": item.Icon, "installedAt": item.InstalledAt,
		})
	}
	response.OK(c, gin.H{"items": out})
}

type canvasPluginResolveReq struct {
	VersionID string `json:"versionId"`
}

// CanvasPluginResolve POST /plugin-packages/resolve —— 下载/校验/解压到暂存。
func CanvasPluginResolve(c *gin.Context) {
	userID := c.GetUint64("user_id")
	var req canvasPluginResolveReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	result, err := service.ResolveCanvasPlugin(c.Request.Context(), db.DB, userID, req.VersionID)
	if err != nil {
		failCanvasPlugin(c, err)
		return
	}
	inspect := gin.H{
		"ok": true, "kind": result.Kind, "id": result.Slug, "slug": result.Slug,
		"name": result.Name, "displayName": result.DisplayName, "version": result.Version,
		"description": result.Description, "author": result.Author,
		"risk": result.Risk, "riskReasons": result.RiskReasons,
		"requiresConsent": result.RequiresConsent, "partial": result.Partial,
		"dependencies": result.Dependencies,
		"permissions":  gin.H{"executesCode": result.RequiresConsent},
	}
	if result.ExistingVersion != "" {
		inspect["conflict"] = gin.H{
			"key":              result.Kind + ":" + result.Slug,
			"installedVersion": result.ExistingVersion,
		}
	}
	response.OK(c, gin.H{"ok": true, "token": result.Token, "inspect": inspect})
}

// canvasPluginUploadMaxBytes 与桌面/市场安装器同一上限（20MB）。
const canvasPluginUploadMaxBytes = 20 << 20

// CanvasPluginUpload POST /plugin-packages/upload —— 用户 zip 上传（Web 本地导入）。
func CanvasPluginUpload(c *gin.Context) {
	userID := c.GetUint64("user_id")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, canvasPluginUploadMaxBytes+1)
	fileHeader, err := c.FormFile("file")
	if err != nil {
		response.FailDef(c, errs.CanvasPluginPackageInvalid)
		return
	}
	if fileHeader.Size > canvasPluginUploadMaxBytes {
		response.FailDef(c, errs.CanvasPluginTooLarge)
		return
	}
	file, err := fileHeader.Open()
	if err != nil {
		response.FailDef(c, errs.CanvasPluginPackageInvalid)
		return
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, canvasPluginUploadMaxBytes+1))
	if err != nil || len(body) > canvasPluginUploadMaxBytes {
		response.FailDef(c, errs.CanvasPluginTooLarge)
		return
	}
	result, err := service.ResolveCanvasPluginUpload(
		c.Request.Context(), db.DB, userID, body, strings.TrimSpace(c.PostForm("iconUrl")),
	)
	if err != nil {
		failCanvasPlugin(c, err)
		return
	}
	response.OK(c, gin.H{
		"token": result.Token,
		"inspect": gin.H{
			"ok": true, "kind": result.Kind, "id": result.Slug, "slug": result.Slug,
			"name": result.Name, "displayName": result.DisplayName, "version": result.Version,
			"description": result.Description, "author": result.Author,
			"risk": result.Risk, "riskReasons": result.RiskReasons,
			"requiresConsent": result.RequiresConsent, "partial": result.Partial,
			"dependencies": result.Dependencies,
			"permissions":  gin.H{"executesCode": result.RequiresConsent},
		},
	})
}

type canvasPluginCommitReq struct {
	Token   string `json:"token"`
	Confirm bool   `json:"confirm"`
	Force   bool   `json:"force"`
	IconURL string `json:"iconUrl"`
	// Agents 是技能安装作用域覆盖（非空；仅技能包允许）。
	Agents []string `json:"agents,omitempty"`
}

// CanvasPluginCommit POST /plugin-packages/commit —— 复核并写安装记录。
func CanvasPluginCommit(c *gin.Context) {
	userID := c.GetUint64("user_id")
	var req canvasPluginCommitReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	key, replaced, err := service.CommitCanvasPlugin(
		c.Request.Context(), db.DB, userID, req.Token, req.Confirm, req.Force, req.IconURL, req.Agents...,
	)
	if err != nil {
		failCanvasPlugin(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true, "key": key, "replaced": replaced})
}

type canvasPluginDiscardReq struct {
	Token string `json:"token"`
}

// CanvasPluginDiscard POST /plugin-packages/discard —— 释放暂存目录。
func CanvasPluginDiscard(c *gin.Context) {
	var req canvasPluginDiscardReq
	_ = c.ShouldBindJSON(&req)
	service.DiscardCanvasPlugin(req.Token)
	response.OK(c, gin.H{"ok": true})
}

// CanvasPluginEntry GET /plugin-packages/:kind/:id/entry —— 同源入口脚本。
func CanvasPluginEntry(c *gin.Context) {
	userID := c.GetUint64("user_id")
	entry, err := service.OpenCanvasPluginEntry(
		c.Request.Context(), db.DB, userID, c.Param("kind"), c.Param("id"),
	)
	if err != nil {
		failCanvasPlugin(c, err)
		return
	}
	defer entry.Reader.Close()
	c.Header("Cache-Control", "private, max-age=31536000, immutable")
	c.Header("X-Content-Type-Options", "nosniff")
	c.DataFromReader(http.StatusOK, entry.Size, "text/javascript; charset=utf-8", entry.Reader, nil)
}

// CanvasPluginRemove DELETE /plugin-packages/:kind/:id —— 删除安装记录（幂等）。
func CanvasPluginRemove(c *gin.Context) {
	userID := c.GetUint64("user_id")
	removed, err := service.RemoveCanvasPlugin(
		c.Request.Context(), db.DB, userID, c.Param("kind"), c.Param("id"),
	)
	if err != nil {
		failCanvasPlugin(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true, "removed": removed})
}

// failCanvasPlugin 把业务 Def 透出，内部错误只回 500（不泄漏路径/存储细节）。
func failCanvasPlugin(c *gin.Context, err error) {
	var def errs.Def
	if errors.As(err, &def) {
		response.FailDef(c, def)
		return
	}
	if errors.Is(err, io.EOF) {
		response.FailDef(c, errs.CanvasPluginPackageInvalid)
		return
	}
	response.FailDef(c, errs.Internal)
}
