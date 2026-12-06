package db

import "testing"

// TestDeferIndexesExist 保证延后清单里的每个名字都真实存在于索引定义中。
//
// 名单与 SQL 分处两处；名字拼错不会报错，只会让"延后"静默失效。
func TestDeferIndexesExist(t *testing.T) {
	byName := map[string]indexDef{}
	for _, idx := range allIndexes() {
		byName[idx.name] = idx
	}
	for name, table := range deferIndexesToPreMigrate {
		idx, ok := byName[name]
		if !ok {
			t.Fatalf("延后清单里的索引 %q 不存在于索引定义中", name)
		}
		if !idx.deferOnBigTable || idx.table != table {
			t.Fatalf("索引 %q 未正确标记延后：defer=%v table=%q（期望 %q）", name, idx.deferOnBigTable, idx.table, table)
		}
	}
}

// TestConcurrentSQL 保证普通索引定义能转成 CONCURRENTLY，且不支持的形状明确失败。
func TestConcurrentSQL(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{`CREATE INDEX IF NOT EXISTS idx_x ON t (a)`, `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_x ON t (a)`, true},
		{`CREATE UNIQUE INDEX IF NOT EXISTS uq_x ON t (a)`, `CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_x ON t (a)`, true},
		{`CREATE INDEX idx_x ON t (a)`, "", false},
	}
	for _, c := range cases {
		got, ok := concurrentSQL(c.in)
		if ok != c.ok || got != c.want {
			t.Fatalf("concurrentSQL(%q) = (%q,%v)，期望 (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}
