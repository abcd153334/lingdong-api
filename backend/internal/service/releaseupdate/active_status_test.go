package releaseupdate

import (
	"regexp"
	"strings"
	"testing"

	"lingdong-api/internal/db"
)

// statusInRe 抓出 `WHERE status IN ('a','b',...)` 里的字面量列表。
var statusInRe = regexp.MustCompile(`(?i)status\s+IN\s*\(([^)]*)\)`)

// TestActiveStatusesMatchIndexPredicate 守住"应用层与数据库层对'占用更新位'的定义一致"。
//
// 两处不同步的症状很难查：
//   - 索引更宽 → 应用以为没在跑，插入却被数据库拦下（用户看到莫名的 409）；
//   - 索引更窄 → 数据库允许两条 active，任务互相覆盖，进度来回跳。
//
// 历史上这两处只靠一句注释约定"必须逐字一致"，没有任何自动化守护；集成用例里
// 抄的还是漏掉 'staged' 的旧谓词，所以这条守护此前完全失效。
func TestActiveStatusesMatchIndexPredicate(t *testing.T) {
	sql, ok := db.IndexSQL("uq_release_update_active_v2")
	if !ok {
		t.Fatal("db/indexes.go 里找不到 uq_release_update_active_v2 —— 索引被改名或删掉了")
	}
	m := statusInRe.FindStringSubmatch(sql)
	if m == nil {
		t.Fatalf("索引 SQL 里找不到 `status IN (...)` 谓词：%s", sql)
	}

	var inIndex []string
	for _, part := range strings.Split(m[1], ",") {
		inIndex = append(inIndex, strings.Trim(strings.TrimSpace(part), "'"))
	}

	want := map[string]bool{}
	for _, s := range ActiveStatuses {
		want[s] = true
	}
	got := map[string]bool{}
	for _, s := range inIndex {
		got[s] = true
	}

	for s := range want {
		if !got[s] {
			t.Errorf("ActiveStatuses 里有 %q，但索引谓词里没有", s)
		}
	}
	for s := range got {
		if !want[s] {
			t.Errorf("索引谓词里有 %q，但 ActiveStatuses 里没有", s)
		}
	}

	// 顺带守住 IsActive 与这份清单同源（它读的就是 ActiveStatuses，这里只是防呆）。
	for s := range got {
		if !IsActive(s) {
			t.Errorf("IsActive(%q) = false，但它出现在唯一索引谓词里", s)
		}
	}
	if IsActive(StatusSuccess) {
		t.Error("IsActive(success) 应为 false：终态不该占用更新位")
	}
}
