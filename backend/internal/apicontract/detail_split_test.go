package apicontract

import "testing"

// TestNoDuplicateDetailKeys 保证按域拆分的多张 detail 表合并后没有 Key 被静默覆盖。
//
// 拆分前单张 map 字面量由编译器保证 Key 唯一；拆成多张后编译器不再检查，
// 因此这里用「合并后条数 == 各组条数之和」补齐这条约束。
func TestNoDuplicateDetailKeys(t *testing.T) {
	groups := []map[string]Detail{
		detailAuthAccount,
		detailApps,
		detailSecurityKeys,
		detailUsageBilling,
		detailTasksFilesStorage,
	}
	sum := 0
	for _, g := range groups {
		sum += len(g)
	}
	if len(details) != sum {
		t.Fatalf("detail 合并存在重复 Key：合并后 %d，分组之和 %d", len(details), sum)
	}
	if len(details) != 100 {
		t.Fatalf("detail Key 数变了：期望 100，实际 %d", len(details))
	}
}
