package controller

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/keyscope"
	"lingdong-api/internal/pkg/response"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/configsync"
)

// 本文件是应用管理弹窗「运营」页签的后端：自定义本地模型使用策略。
//
// 策略存 apps 表（按应用隔离），桌面端通过
// GET /api/user/apps/:slug/local-models 读取最终布尔结果。
// 环境变量 AI_VIDEO_LOCAL_MODELS_ENABLED 已彻底移除，这里是唯一来源。

// AdminAppOperationsGet 处理 GET /api/admin/apps/{id}/operations。
func AdminAppOperationsGet(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	response.OK(c, appsvc.AdminLocalModelsOf(a))
}

// adminAppOperationsReq 是运营配置保存请求。
type adminAppOperationsReq struct {
	Mode     string `json:"mode"`
	MinGroup string `json:"min_group"`
}

// AdminAppOperationsUpdate 处理 PUT /api/admin/apps/{id}/operations。
func AdminAppOperationsUpdate(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var req adminAppOperationsReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	minGroup, msg := appsvc.NormalizeLocalModelsInput(req.Mode, req.MinGroup)
	if msg != "" {
		response.FailDef(c, errs.InvalidParam.WithMessage(msg))
		return
	}
	mode := appsvc.NormalizeLocalModelsMode(req.Mode)
	now := db.DB.NowFunc()
	if err := db.DB.WithContext(c.Request.Context()).Model(&model.App{}).
		Where("id = ?", a.ID).
		Updates(map[string]any{
			"local_models_mode":      mode,
			"local_models_min_group": minGroup,
			"updated_at":             now,
		}).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppOperationsUpdate, "app",
		strconv.FormatUint(a.ID, 10),
		map[string]any{"local_models_mode": mode, "local_models_min_group": minGroup})
	// 用户策略端点与 SSE 都走公开面应用快照（AppBySlug），必须立刻失效；
	// 多实例部署再由 configsync 广播一次，避免其他实例等满 10s 快照 TTL。
	appsvc.InvalidateAppPublic()
	configsync.NotifyApp()

	a.LocalModelsMode = mode
	a.LocalModelsMinGroup = minGroup
	a.UpdatedAt = now
	response.OK(c, appsvc.AdminLocalModelsOf(a))
}

// localModelsAppOf 解析 slug 并做托管密钥作用域校验。
//
// 应用清单属于平台拓扑：不因为 slug 可猜，就让 A 应用的密钥读到 B 应用的策略。
func localModelsAppOf(c *gin.Context) (*model.App, bool) {
	slug := strings.TrimSpace(c.Param("slug"))
	if slug == "" {
		response.FailDef(c, errs.InvalidParam)
		return nil, false
	}
	a, err := appsvc.AppBySlug(c.Request.Context(), slug)
	if err != nil {
		if errors.Is(err, appsvc.ErrNotFound) {
			response.FailDef(c, errs.AppNotFound)
			return nil, false
		}
		response.FailDef(c, errs.Internal)
		return nil, false
	}
	if s, ok := keyscope.Of(c); ok && s.Hosted && s.AppID != a.ID {
		response.FailDef(c, errs.AppNotFound)
		return nil, false
	}
	return a, true
}

// userAppLocalModels 处理 GET /api/user/apps/{slug}/local-models。
//
// 只读、无副作用：返回当前登录用户的最终策略与解锁进度。
func UserAppLocalModels(c *gin.Context) {
	ctx := c.Request.Context()
	a, ok := localModelsAppOf(c)
	if !ok {
		return
	}
	// 分组是判定的唯一用户输入。用与 /api/user/self 同一条链路的
	// c.GetUint64("user_id")，不信任任何请求头里的自报分组。
	var u model.User
	if err := db.DB.WithContext(ctx).Select("id", `"group"`).
		First(&u, c.GetUint64("user_id")).Error; err != nil {
		response.FailDef(c, errs.SessionExpired)
		return
	}
	p, err := appsvc.BuildLocalModelsView(ctx, db.DB, a, &u)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, p)
}

// UserAppLocalModelsStream 处理 GET /api/user/apps/{slug}/local-models/stream。
//
// 5 秒重算一次策略并通过 SSE 推送变化：管理员改配置、用户升级分组都不需要
// 重启桌面端。只在变化时下发，15 秒心跳保活。
func UserAppLocalModelsStream(c *gin.Context) {
	ctx := c.Request.Context()
	a, ok := localModelsAppOf(c)
	if !ok {
		return
	}
	uid := c.GetUint64("user_id")
	loadUser := func() (*model.User, bool) {
		var u model.User
		if err := db.DB.WithContext(ctx).Select("id", `"group"`).First(&u, uid).Error; err != nil {
			return nil, false
		}
		return &u, true
	}
	u, ok := loadUser()
	if !ok {
		response.FailDef(c, errs.SessionExpired)
		return
	}
	build := func() (appsvc.LocalModelsPolicy, bool) {
		// 每轮重新按 slug 取应用：管理员保存后快照会被失效，这里才能拿到新配置。
		cur, err := appsvc.AppBySlug(ctx, a.Slug)
		if err != nil {
			return appsvc.LocalModelsPolicy{}, false
		}
		p, err := appsvc.BuildLocalModelsView(ctx, db.DB, cur, u)
		if err != nil {
			return appsvc.LocalModelsPolicy{}, false
		}
		return p, true
	}
	p, ok := build()
	if !ok {
		response.FailDef(c, errs.Internal)
		return
	}

	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	send := func(event string, payload any) {
		c.SSEvent(event, payload)
		c.Writer.Flush()
	}
	send("policy", p)
	last, _ := json.Marshal(p)

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fresh, ok := loadUser()
			if !ok {
				return
			}
			u = fresh
			next, ok := build()
			if !ok {
				// 应用被删/配置暂时不可读：保持连接，下一轮重试。
				continue
			}
			buf, _ := json.Marshal(next)
			if string(buf) == string(last) {
				continue
			}
			last = buf
			send("policy", next)
		case <-ping.C:
			send("ping", gin.H{})
		}
	}
}
