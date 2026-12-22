package canvasapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestBuiltinSkillHelpersExposeOnlyBuiltinData 校验公开只读投影的纯读取 helper。
func TestBuiltinSkillHelpersExposeOnlyBuiltinData(t *testing.T) {
	skills, err := builtinSkillItems()
	if err != nil {
		t.Fatalf("内置技能读取失败: %v", err)
	}
	if len(skills) == 0 {
		t.Fatal("内置技能列表不应为空")
	}
	for _, item := range skills {
		if item["source"] != "builtin" {
			t.Fatalf("内置技能投影 source 异常: %v", item)
		}
		if _, leaked := item["userId"]; leaked {
			t.Fatalf("内置技能投影不得包含用户字段: %v", item)
		}
	}
	slug, _ := skills[0]["slug"].(string)
	files, ok := builtinSkillFiles(slug)
	if !ok || len(files) == 0 {
		t.Fatalf("内置技能 %q 文件树为空", slug)
	}
	var samplePath string
	for _, f := range files {
		if p, _ := f["path"].(string); strings.HasSuffix(strings.ToLower(p), ".md") {
			samplePath = p
			break
		}
	}
	if samplePath == "" {
		t.Fatal("内置技能缺少 Markdown 示例文件")
	}
	text, found, readErr := readBuiltinSkillText(slug, samplePath)
	if readErr != nil || !found || text == "" {
		t.Fatalf("读取内置技能文件失败: ok=%v err=%v len=%d", found, readErr, len(text))
	}
	if _, found, _ := readBuiltinSkillText(slug, "../escape.md"); found {
		t.Fatal("越级路径不应命中内置技能文件")
	}
	if _, found, _ := readBuiltinSkillText("not-a-real-skill", "SKILL.md"); found {
		t.Fatal("不存在的技能不应命中内置读取")
	}
}

// TestBuiltinAgentHelper 校验内置智能体列表投影非空且为合法 JSON。
func TestBuiltinAgentHelper(t *testing.T) {
	raws, err := builtinAgentRawList()
	if err != nil {
		t.Fatalf("内置智能体读取失败: %v", err)
	}
	if len(raws) == 0 {
		t.Fatal("内置智能体列表不应为空")
	}
	for _, raw := range raws {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil || doc["id"] == nil {
			t.Fatalf("内置智能体 JSON 异常: %s", string(raw))
		}
	}
	merged := mergeAgentManifests(raws, nil)
	if len(merged) != len(raws) {
		t.Fatalf("内置智能体合并数量变化: %d -> %d", len(raws), len(merged))
	}
}

// TestPublicRouteRejectsUnknownAppSlug 未知应用标识在进入内置读取前返回 404。
func TestPublicRouteRejectsUnknownAppSlug(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/apps/BAD_SLUG!/canvas/skills", nil)
	c.Params = gin.Params{{Key: "slug", Value: "BAD_SLUG!"}}
	publicListSkills(c)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("非法 slug 应 404，实际 %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "app_not_found") {
		t.Fatalf("错误码应为 app_not_found: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/apps/BAD_SLUG!/canvas/agents/123", nil)
	c.Params = gin.Params{{Key: "slug", Value: "BAD_SLUG!"}, {Key: "id", Value: "canvas-director"}}
	publicGetAgent(c)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "app_not_found") {
		t.Fatalf("非法 slug agent 详情应 app_not_found，实际 %d %s", rec.Code, rec.Body.String())
	}
}

// TestBuiltinSkillFilesRejectMissingSkill 不存在的技能文件树返回 false。
func TestBuiltinSkillFilesRejectMissingSkill(t *testing.T) {
	if _, ok := builtinSkillFiles("not-a-real-skill"); ok {
		t.Fatal("不存在的内置技能不应返回文件树")
	}
}