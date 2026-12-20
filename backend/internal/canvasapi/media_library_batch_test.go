package canvasapi

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

const mediaBatchPath = "/api/canvas/media-library/batch"

func mediaBatchDo(t *testing.T, r *gin.Engine, body any) *httptest.ResponseRecorder {
	t.Helper()
	return mediaDo(r, http.MethodPost, mediaBatchPath, "application/json", mediaJSONBody(t, body))
}

func mediaBatch(t *testing.T, r *gin.Engine, body any) mediaOpResultsWire {
	t.Helper()
	w := mediaBatchDo(t, r, body)
	if w.Code != http.StatusOK {
		t.Fatalf("批量操作失败：%d %s", w.Code, w.Body.String())
	}
	var out mediaOpResultsWire
	mediaDecode(t, w, &out)
	return out
}

// mediaItemRowOf 按 id 读素材行；每次都用全新变量 —— 复用同一个结构体做 Take 会带上旧主键条件。
func mediaItemRowOf(t *testing.T, gdb *gorm.DB, id string) model.CanvasMediaItem {
	t.Helper()
	var row model.CanvasMediaItem
	if err := gdb.Where("id = ?", id).Take(&row).Error; err != nil {
		t.Fatalf("读素材 %s 失败: %v", id, err)
	}
	return row
}

// 批量 move：逐条结果顺序与入参一致、部分失败不中断、move 到 null、每条成功更新 updated_at、不校验到期。
func TestMediaLibraryBatchOps(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	other := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)
	theirs := mediaTestEngine(other)

	groupA := mediaSeedGroup(t, gdb, uid, "分组A")
	groupB := mediaSeedGroup(t, gdb, uid, "分组B")

	a := mediaUpload(t, r, map[string]string{"name": "A"}, "a.png", mediaPNG(32))
	b := mediaUpload(t, r, map[string]string{"name": "B"}, "b.png", mediaPNG(32))
	c := mediaUpload(t, r, map[string]string{"name": "C"}, "c.png", mediaPNG(32))
	otherItem := mediaUpload(t, theirs, map[string]string{"name": "他人"}, "x.png", mediaPNG(32))

	// move：结果顺序必须与入参一致（入参刻意乱序）。
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", a.ID).
		Update("updated_at", old).Error; err != nil {
		t.Fatalf("改 updated_at 失败: %v", err)
	}
	out := mediaBatch(t, r, map[string]any{
		"op": mediaBatchOpMove, "ids": []string{c.ID, a.ID, b.ID}, "group_id": groupA,
	})
	wantOrder := []string{c.ID, a.ID, b.ID}
	if len(out.Results) != len(wantOrder) {
		t.Fatalf("逐条结果数量不符：%+v", out.Results)
	}
	for i, id := range wantOrder {
		if out.Results[i].ID != id || !out.Results[i].OK || out.Results[i].Error != "" {
			t.Fatalf("第 %d 条应成功：%+v", i, out.Results[i])
		}
	}
	row := mediaItemRowOf(t, gdb, a.ID)
	if row.GroupID == nil || *row.GroupID != groupA {
		t.Fatalf("move 未落库：%+v", row)
	}
	if !row.UpdatedAt.After(old) {
		t.Fatalf("每条成功必须更新 updated_at：%v", row.UpdatedAt)
	}

	// move 到 null = 移出分组。
	out = mediaBatch(t, r, map[string]any{
		"op": mediaBatchOpMove, "ids": []string{a.ID}, "group_id": nil,
	})
	if len(out.Results) != 1 || !out.Results[0].OK {
		t.Fatalf("移出分组应成功：%+v", out.Results)
	}
	if row := mediaItemRowOf(t, gdb, a.ID); row.GroupID != nil {
		t.Fatalf("移出分组后 group_id 必须为 NULL：%+v", row)
	}

	// 部分失败：他人 id 与不存在的 id 只标记自己，不中断其他条目。
	unknown := "01J0000000000000000000000"
	out = mediaBatch(t, r, map[string]any{
		"op":  mediaBatchOpMove,
		"ids": []string{a.ID, otherItem.ID, unknown, b.ID}, "group_id": groupB,
	})
	if len(out.Results) != 4 {
		t.Fatalf("逐条结果数量不符：%+v", out.Results)
	}
	if out.Results[0].ID != a.ID || !out.Results[0].OK {
		t.Fatalf("第 1 条应成功：%+v", out.Results[0])
	}
	if out.Results[1].ID != otherItem.ID || out.Results[1].OK || out.Results[1].Error != "not_found" {
		t.Fatalf("他人素材必须 ok:false + not_found：%+v", out.Results[1])
	}
	if out.Results[2].ID != unknown || out.Results[2].OK || out.Results[2].Error != "not_found" {
		t.Fatalf("不存在的 id 必须 ok:false + not_found：%+v", out.Results[2])
	}
	if out.Results[3].ID != b.ID || !out.Results[3].OK {
		t.Fatalf("最后一条应成功（不被前面的失败中断）：%+v", out.Results[3])
	}
	for _, id := range []string{a.ID, b.ID} {
		if row := mediaItemRowOf(t, gdb, id); row.GroupID == nil || *row.GroupID != groupB {
			t.Fatalf("成功条目必须落库：%+v", row)
		}
	}
	if row := mediaItemRowOf(t, gdb, otherItem.ID); row.GroupID != nil {
		t.Fatalf("他人素材不得被改动：%+v", row)
	}

	// 批量只动元数据：已到期的素材仍可移动（列表/详情才按到期过滤）。
	if err := gdb.Model(&model.LongTermFile{}).
		Where("id = (SELECT longterm_file_id FROM canvas_media_items WHERE id = ?)", c.ID).
		Update("expires_at", time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatalf("改过期时间失败: %v", err)
	}
	out = mediaBatch(t, r, map[string]any{
		"op": mediaBatchOpMove, "ids": []string{c.ID}, "group_id": nil,
	})
	if len(out.Results) != 1 || !out.Results[0].OK {
		t.Fatalf("批量不得校验到期：%+v", out.Results)
	}
}

// 批量参数校验：非法 op、缺 ids、缺目标键、目标不属于本人、ids 超上限一律 400，且不得动任何素材。
func TestMediaLibraryBatchValidation(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	other := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)

	group := mediaSeedGroup(t, gdb, uid, "分组")
	otherGroup := mediaSeedGroup(t, gdb, other, "他人分组")
	item := mediaUpload(t, r, map[string]string{"name": "图"}, "a.png", mediaPNG(32))

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"非法 op", map[string]any{"op": "delete", "ids": []string{item.ID}, "group_id": group}},
		{"缺 ids", map[string]any{"op": mediaBatchOpMove, "group_id": group}},
		{"move 缺 group_id", map[string]any{"op": mediaBatchOpMove, "ids": []string{item.ID}}},
		{"空 group_id", map[string]any{"op": mediaBatchOpMove, "ids": []string{item.ID}, "group_id": ""}},
		{"他人分组", map[string]any{"op": mediaBatchOpMove, "ids": []string{item.ID}, "group_id": otherGroup}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mediaFail(t, mediaBatchDo(t, r, tc.body), http.StatusBadRequest, "invalid_param")
		})
	}

	// ids 超上限（去重前计数）→ 400。
	ids := make([]string, 0, mediaMaxBatchIDs+1)
	for i := 0; i <= mediaMaxBatchIDs; i++ {
		ids = append(ids, "01J00000000000000000000"+strconv.Itoa(i%100))
	}
	mediaFail(t, mediaBatchDo(t, r, map[string]any{
		"op": mediaBatchOpMove, "ids": ids, "group_id": nil,
	}), http.StatusBadRequest, "invalid_param")

	// 请求级校验失败时不得动任何素材。
	if row := mediaItemRowOf(t, gdb, item.ID); row.GroupID != nil {
		t.Fatalf("校验失败不得写库：%+v", row)
	}

	// 空 ids 数组 → 200 空结果。
	out := mediaBatch(t, r, map[string]any{"op": mediaBatchOpMove, "ids": []string{}, "group_id": group})
	if len(out.Results) != 0 {
		t.Fatalf("空 ids 必须返回空结果：%+v", out.Results)
	}
}
