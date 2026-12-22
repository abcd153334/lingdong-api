package canvasapi

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/apicontract"
	"lingdong-api/internal/canvasbuiltin"
	"lingdong-api/internal/controller"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/pkg/canvasstore"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// RegisterPublic 注册应用公开面的内置技能/智能体只读端点。
//
// 挂在 `/api/apps` 公开组（已带 Audit/PublicNoStore/ScopeGuard），GET 与 HEAD
// 成对注册并各挂独立限流桶；缓存时长与限流额度统一来自 apicontract。
func RegisterPublic(g *gin.RouterGroup) {
	routes := []struct {
		path string
		key  string
		h    gin.HandlerFunc
	}{
		{"/:slug/canvas/skills", "apps.canvas_skills", publicListSkills},
		{"/:slug/canvas/skills/:skill/files", "apps.canvas_skill_files", publicListSkillFiles},
		{"/:slug/canvas/skills/:skill/file", "apps.canvas_skill_file", publicReadSkillFile},
		{"/:slug/canvas/agents", "apps.canvas_agents", publicListAgents},
		{"/:slug/canvas/agents/:id", "apps.canvas_agent", publicGetAgent},
	}
	for _, r := range routes {
		g.GET(r.path, middleware.RateLimitPublic(r.key), r.h)
		g.HEAD(r.path, middleware.RateLimitPublic(r.key), r.h)
	}
}

// publicListSkills 处理 GET/HEAD /api/apps/:slug/canvas/skills（仅内置技能）。
func publicListSkills(c *gin.Context) {
	if !controller.EnsurePublicApp(c) {
		return
	}
	items, err := builtinSkillItems()
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	controller.RespondCachedJSON(c, items, apicontract.MustPublicPolicy("apps.canvas_skills").MaxAge)
}

// publicListSkillFiles 处理 GET/HEAD /api/apps/:slug/canvas/skills/:skill/files（仅内置技能）。
func publicListSkillFiles(c *gin.Context) {
	if !controller.EnsurePublicApp(c) {
		return
	}
	slug := strings.TrimSpace(c.Param("skill"))
	out, ok := builtinSkillFiles(slug)
	if !ok {
		response.FailDef(c, errs.CanvasPluginNotFound)
		return
	}
	controller.RespondCachedJSON(c, out, apicontract.MustPublicPolicy("apps.canvas_skill_files").MaxAge)
}

// publicReadSkillFile 处理 GET/HEAD /api/apps/:slug/canvas/skills/:skill/file?path=（仅内置技能）。
func publicReadSkillFile(c *gin.Context) {
	if !controller.EnsurePublicApp(c) {
		return
	}
	slug := strings.TrimSpace(c.Param("skill"))
	clean, err := normalizeRel(c.Query("path"))
	if err != nil || clean == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	text, ok, readErr := readBuiltinSkillText(slug, clean)
	if !ok {
		response.FailDef(c, errs.CanvasPluginNotFound)
		return
	}
	switch readErr {
	case nil:
		controller.RespondCachedJSON(c, text, apicontract.MustPublicPolicy("apps.canvas_skill_file").MaxAge)
	case errSkillPathInvalid:
		response.FailDef(c, errs.CanvasPathInvalid)
	case errSkillTooLarge:
		response.FailDef(c, errs.CanvasFileTooLarge)
	default:
		response.FailDef(c, errs.CanvasPluginNotFound)
	}
}

// publicListAgents 处理 GET/HEAD /api/apps/:slug/canvas/agents（仅内置智能体）。
func publicListAgents(c *gin.Context) {
	if !controller.EnsurePublicApp(c) {
		return
	}
	builtinRaw, err := builtinAgentRawList()
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	items := mergeAgentManifests(builtinRaw, nil)
	controller.RespondCachedJSON(c, items, apicontract.MustPublicPolicy("apps.canvas_agents").MaxAge)
}

// publicGetAgent 处理 GET/HEAD /api/apps/:slug/canvas/agents/:id（仅内置智能体）。
func publicGetAgent(c *gin.Context) {
	if !controller.EnsurePublicApp(c) {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if !canvasstore.ValidAgentID(id) {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	raw, ok := canvasbuiltin.Agent(id)
	if !ok {
		response.FailDef(c, errs.NotFound)
		return
	}
	controller.RespondCachedJSON(c, json.RawMessage(raw), apicontract.MustPublicPolicy("apps.canvas_agent").MaxAge)
}