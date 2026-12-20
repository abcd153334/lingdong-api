package canvasapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/ulid"
)

const (
	mediaGroupsPath = "/api/canvas/media-library/groups"
)

// ---------- 测试助手（P2） ----------

func mediaJSONBody(t *testing.T, body any) io.Reader {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("序列化请求体失败: %v", err)
	}
	return bytes.NewReader(raw)
}

func mediaCreateGroup(t *testing.T, r *gin.Engine, name string) mediaGroupWire {
	t.Helper()
	w := mediaDo(r, http.MethodPost, mediaGroupsPath, "application/json",
		mediaJSONBody(t, map[string]any{"name": name}))
	if w.Code != http.StatusOK {
		t.Fatalf("建分组失败：%d %s", w.Code, w.Body.String())
	}
	var out mediaGroupWire
	mediaDecode(t, w, &out)
	return out
}

func mediaPatchGroup(t *testing.T, r *gin.Engine, id string, body map[string]any) mediaGroupWire {
	t.Helper()
	w := mediaDo(r, http.MethodPatch, mediaGroupsPath+"/"+id, "application/json", mediaJSONBody(t, body))
	if w.Code != http.StatusOK {
		t.Fatalf("改分组失败：%d %s", w.Code, w.Body.String())
	}
	var out mediaGroupWire
	mediaDecode(t, w, &out)
	return out
}

func mediaGetGroups(t *testing.T, r *gin.Engine) []mediaGroupWire {
	t.Helper()
	w := mediaDo(r, http.MethodGet, mediaGroupsPath, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("分组列表失败：%d %s", w.Code, w.Body.String())
	}
	var out []mediaGroupWire
	mediaDecode(t, w, &out)
	return out
}

// mediaEnsureIndex 用**索引真实定义**建约束：测试 schema 只跑 AutoMigrate，不跑 EnsureIndexes。
func mediaEnsureIndex(t *testing.T, gdb *gorm.DB, name string) {
	t.Helper()
	sql, ok := db.IndexSQL(name)
	if !ok {
		t.Fatalf("索引 %s 未登记在 db/indexes.go", name)
	}
	if err := gdb.Exec(sql).Error; err != nil {
		t.Fatalf("建索引 %s 失败: %v", name, err)
	}
}

// ---------- 分组 ----------

// 分组 CRUD：追加排序、重名 400、越权 404、空 body 400、删除后素材 group_id 变 NULL 且素材仍在。
func TestMediaGroupCRUD(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	other := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)
	theirs := mediaTestEngine(other)

	// 空列表必须下发 []（不是 null）。
	w := mediaDo(r, http.MethodGet, mediaGroupsPath, "", nil)
	var empty json.RawMessage
	mediaDecode(t, w, &empty)
	if string(empty) != "[]" {
		t.Fatalf("空分组列表必须下发 []，实际 %s", empty)
	}

	g1 := mediaCreateGroup(t, r, "  分组一  ")
	if g1.ID == "" || g1.Name != "分组一" || g1.SortOrder != 1 {
		t.Fatalf("建分组线形状不符：%+v", g1)
	}
	g2 := mediaCreateGroup(t, r, "分组二")
	if g2.SortOrder != 2 {
		t.Fatalf("新分组必须追加到末尾：%+v", g2)
	}
	// 恰好 120 字符通过，121 拒绝。
	g3 := mediaCreateGroup(t, r, strings.Repeat("字", mediaGroupNameMaxRunes))
	if g3.SortOrder != 3 {
		t.Fatalf("第三个分组顺序不符：%+v", g3)
	}

	// 重名 / 空名 / 超长名一律 400。
	mediaFail(t, mediaDo(r, http.MethodPost, mediaGroupsPath, "application/json",
		strings.NewReader(`{"name":"分组一"}`)), http.StatusBadRequest, "invalid_param")
	mediaFail(t, mediaDo(r, http.MethodPost, mediaGroupsPath, "application/json",
		strings.NewReader(`{"name":"   "}`)), http.StatusBadRequest, "invalid_param")
	mediaFail(t, mediaDo(r, http.MethodPost, mediaGroupsPath, "application/json",
		mediaJSONBody(t, map[string]any{"name": strings.Repeat("字", mediaGroupNameMaxRunes+1)})),
		http.StatusBadRequest, "invalid_param")

	// 列表：sort_order ASC, id ASC。
	list := mediaGetGroups(t, r)
	if len(list) != 3 || list[0].ID != g1.ID || list[1].ID != g2.ID || list[2].ID != g3.ID {
		t.Fatalf("分组列表顺序不符：%+v", list)
	}
	// 他人的分组不得出现在列表里。
	otherGroup := mediaSeedGroup(t, gdb, other, "他人分组")
	for _, g := range mediaGetGroups(t, r) {
		if g.ID == otherGroup {
			t.Fatal("他人分组不得出现在列表里")
		}
	}

	// 越权：PATCH / DELETE 他人分组 → 404。
	mediaFail(t, mediaDo(r, http.MethodPatch, mediaGroupsPath+"/"+otherGroup, "application/json",
		strings.NewReader(`{"name":"改名"}`)), http.StatusNotFound, "not_found")
	mediaFail(t, mediaDo(r, http.MethodDelete, mediaGroupsPath+"/"+otherGroup, "", nil),
		http.StatusNotFound, "not_found")
	// 我改不了别人的，别人也改不了我的。
	mediaFail(t, mediaDo(theirs, http.MethodDelete, mediaGroupsPath+"/"+g1.ID, "", nil),
		http.StatusNotFound, "not_found")

	// PATCH：改名 + 改序；重名 400；空 body 400。
	patched := mediaPatchGroup(t, r, g1.ID, map[string]any{"name": "改名后", "sort_order": 9})
	if patched.ID != g1.ID || patched.Name != "改名后" || patched.SortOrder != 9 {
		t.Fatalf("分组更新未生效：%+v", patched)
	}
	mediaFail(t, mediaDo(r, http.MethodPatch, mediaGroupsPath+"/"+g1.ID, "application/json",
		strings.NewReader(`{"name":"分组二"}`)), http.StatusBadRequest, "invalid_param")
	mediaFail(t, mediaDo(r, http.MethodPatch, mediaGroupsPath+"/"+g1.ID, "application/json",
		strings.NewReader(`{}`)), http.StatusBadRequest, "invalid_param")
	// 改名成自己现在的名字不算重名。
	if got := mediaPatchGroup(t, r, g1.ID, map[string]any{"name": "改名后"}); got.Name != "改名后" {
		t.Fatalf("改回同名应成功：%+v", got)
	}

	// 删除分组：素材 group_id 变 NULL，素材仍在。
	item := mediaUpload(t, r, map[string]string{"name": "图", "group_id": g2.ID}, "a.png", mediaPNG(32))
	if item.GroupID == nil || *item.GroupID != g2.ID {
		t.Fatalf("素材应已入组：%+v", item)
	}
	w = mediaDo(r, http.MethodDelete, mediaGroupsPath+"/"+g2.ID, "", nil)
	var deleted mediaDeletedWire
	mediaDecode(t, w, &deleted)
	if !deleted.Deleted {
		t.Fatalf("删除响应不符：%+v", deleted)
	}
	var row model.CanvasMediaItem
	if err := gdb.Where("id = ?", item.ID).Take(&row).Error; err != nil {
		t.Fatalf("删除分组不得删素材: %v", err)
	}
	if row.GroupID != nil {
		t.Fatalf("删除分组后素材 group_id 必须为 NULL：%+v", row)
	}
	var n int64
	if err := gdb.Model(&model.CanvasMediaGroup{}).Where("id = ?", g2.ID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("分组行应被硬删：n=%d err=%v", n, err)
	}
	// 再删一次 → 404（无墓碑）。
	mediaFail(t, mediaDo(r, http.MethodDelete, mediaGroupsPath+"/"+g2.ID, "", nil),
		http.StatusNotFound, "not_found")
}

// reorder：ids 必须恰好等于本人全部分组集合（多 / 少 / 重复 / 他人 id → 400），按数组下标写回。
func TestMediaGroupReorder(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	other := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)

	a := mediaCreateGroup(t, r, "A")
	b := mediaCreateGroup(t, r, "B")
	c := mediaCreateGroup(t, r, "C")
	otherGroup := mediaSeedGroup(t, gdb, other, "他人")

	reorder := func(ids []string) *httptest.ResponseRecorder {
		return mediaDo(r, http.MethodPost, mediaGroupsPath+"/reorder", "application/json",
			mediaJSONBody(t, map[string]any{"ids": ids}))
	}
	// 多（含他人 id）/ 少 / 重复 / 空 → 400。
	mediaFail(t, reorder([]string{c.ID, a.ID, b.ID, otherGroup}), http.StatusBadRequest, "invalid_param")
	mediaFail(t, reorder([]string{c.ID, a.ID}), http.StatusBadRequest, "invalid_param")
	mediaFail(t, reorder([]string{c.ID, a.ID, b.ID, a.ID}), http.StatusBadRequest, "invalid_param")
	mediaFail(t, reorder([]string{}), http.StatusBadRequest, "invalid_param")

	w := reorder([]string{c.ID, a.ID, b.ID})
	var out []mediaGroupWire
	mediaDecode(t, w, &out)
	if len(out) != 3 || out[0].ID != c.ID || out[1].ID != a.ID || out[2].ID != b.ID {
		t.Fatalf("reorder 必须按新顺序返回：%+v", out)
	}
	for i, id := range []string{c.ID, a.ID, b.ID} {
		var row model.CanvasMediaGroup
		if err := gdb.Where("id = ? AND user_id = ?", id, uid).Take(&row).Error; err != nil {
			t.Fatalf("读分组失败: %v", err)
		}
		if row.SortOrder != i {
			t.Fatalf("sort_order 必须按数组下标写回：id=%s got=%d want=%d", id, row.SortOrder, i)
		}
	}
	// 他人分组不受影响。
	var theirs model.CanvasMediaGroup
	if err := gdb.Where("id = ?", otherGroup).Take(&theirs).Error; err != nil {
		t.Fatalf("读他人分组失败: %v", err)
	}
	if theirs.SortOrder != 0 {
		t.Fatalf("他人分组不得被改序：%+v", theirs)
	}
	// 列表口径与 reorder 返回一致。
	list := mediaGetGroups(t, r)
	if len(list) != 3 || list[0].ID != c.ID || list[1].ID != a.ID || list[2].ID != b.ID {
		t.Fatalf("列表顺序必须与 reorder 一致：%+v", list)
	}
}

// DB 唯一索引冲突（23505）必须映射成 400，不得 500：并发下「先查再插」必然漏。
func TestMediaGroupNameConflictMapsTo400(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)
	mediaEnsureIndex(t, gdb, "uq_canvas_media_groups_user_name")

	// 在 INSERT 之前先落一条同名行：模拟应用层查重之后的并发窗口。
	if err := gdb.Callback().Create().Before("gorm:create").Register("test:media_group_dup",
		func(tx *gorm.DB) {
			row, ok := tx.Statement.Dest.(*model.CanvasMediaGroup)
			if !ok {
				return
			}
			_ = tx.Exec(`INSERT INTO canvas_media_groups
				(id, user_id, name, sort_order, created_at, updated_at)
				VALUES (?, ?, ?, 0, now(), now())`, ulid.New(), row.UserID, row.Name).Error
		}); err != nil {
		t.Fatalf("注册回调失败: %v", err)
	}
	t.Cleanup(func() { _ = gdb.Callback().Create().Remove("test:media_group_dup") })

	mediaFail(t, mediaDo(r, http.MethodPost, mediaGroupsPath, "application/json",
		strings.NewReader(`{"name":"并发重名"}`)), http.StatusBadRequest, "invalid_param")
}
