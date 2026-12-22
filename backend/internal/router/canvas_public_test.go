package router_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsvc "lingdong-api/internal/service/app"
)

// TestCanvasPublicReadRoutes 覆盖公开内置技能/智能体的匿名只读行为。
func TestCanvasPublicReadRoutes(t *testing.T) {
	r, _ := setupUserAPI(t)
	app := seedApp(t, "pub-canvas")
	appsvc.ResetPublicCacheForTest()

	get := func(path string, withCookie bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://example.com"+path, nil)
		if withCookie {
			req.AddCookie(&http.Cookie{Name: "ld_session", Value: "forged"})
			req.Header.Set("Authorization", "Bearer forged")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	base := "/api/apps/" + app.Slug + "/canvas"
	skills := get(base+"/skills", false)
	if skills.Code != http.StatusOK {
		t.Fatalf("内置技能目录应 200，实际 %d %s", skills.Code, skills.Body.String())
	}
	skillsWithCred := get(base+"/skills", true)
	if skillsWithCred.Code != http.StatusOK || skillsWithCred.Body.String() != skills.Body.String() {
		t.Fatalf("携带凭证的公开技能目录应与匿名一致，实际 %d", skillsWithCred.Code)
	}
	if !strings.Contains(skills.Body.String(), `"source":"builtin"`) {
		t.Fatalf("公开技能目录缺少内置投影: %s", skills.Body.String())
	}

	var firstSkill struct {
		Data []struct {
			Slug string `json:"slug"`
		} `json:"data"`
	}
	if err := json.Unmarshal(skills.Body.Bytes(), &firstSkill); err != nil || len(firstSkill.Data) == 0 {
		t.Fatalf("解析公开技能目录失败: %v %s", err, skills.Body.String())
	}
	skillSlug := firstSkill.Data[0].Slug

	files := get(base+"/skills/"+skillSlug+"/files", false)
	if files.Code != http.StatusOK {
		t.Fatalf("内置技能文件树应 200，实际 %d %s", files.Code, files.Body.String())
	}
	file := get(base+"/skills/"+skillSlug+"/file?path=SKILL.md", false)
	if file.Code != http.StatusOK {
		t.Fatalf("内置技能 SKILL.md 应 200，实际 %d %s", file.Code, file.Body.String())
	}
	if bad := get(base+"/skills/"+skillSlug+"/file?path=../escape.md", false); bad.Code != http.StatusBadRequest {
		t.Fatalf("越级路径应 400，实际 %d %s", bad.Code, bad.Body.String())
	}
	if missing := get(base+"/skills/not-a-real-skill/files", false); missing.Code != http.StatusNotFound {
		t.Fatalf("不存在内置技能应 404，实际 %d %s", missing.Code, missing.Body.String())
	}

	agents := get(base+"/agents", false)
	if agents.Code != http.StatusOK {
		t.Fatalf("内置智能体目录应 200，实际 %d %s", agents.Code, agents.Body.String())
	}
	var agentList struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(agents.Body.Bytes(), &agentList); err != nil || len(agentList.Data) == 0 {
		t.Fatalf("解析公开智能体目录失败: %v %s", err, agents.Body.String())
	}
	agent := get(base+"/agents/"+agentList.Data[0].ID, false)
	if agent.Code != http.StatusOK {
		t.Fatalf("内置智能体详情应 200，实际 %d %s", agent.Code, agent.Body.String())
	}
	if bad := get(base+"/agents/BAD_ID!", false); bad.Code != http.StatusBadRequest {
		t.Fatalf("非法智能体 id 应 400，实际 %d %s", bad.Code, bad.Body.String())
	}

	// HEAD 与 GET 配对。
	req := httptest.NewRequest(http.MethodHead, "http://example.com"+base+"/skills", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD 公开技能目录应 200，实际 %d", rec.Code)
	}

	// 旧鉴权路由匿名仍 401。
	for _, path := range []string{"/api/canvas/skills", "/api/canvas/agent", "/api/canvas/projects"} {
		req := httptest.NewRequest(http.MethodGet, "http://example.com"+path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s 匿名应 401，实际 %d", path, rec.Code)
		}
	}
}