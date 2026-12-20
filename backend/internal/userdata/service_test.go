package userdata

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// 数据库集成用例：需要 LD_TEST_DSN（URL 形式，便于追加 search_path 隔离到独立 schema）。
const testSchema = "ld_test_userdata"

func withTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + testSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+testSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.UserData{}, &model.UserDataClock{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + testSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func putItems(t *testing.T, userID uint64, items ...PutItem) (int64, []PutResult) {
	t.Helper()
	revision, results, err := Put(context.Background(), userID, 0, items)
	if err != nil {
		t.Fatalf("Put 失败: %v", err)
	}
	return revision, results
}

func generalItem(value map[string]any) PutItem {
	raw, _ := json.Marshal(value)
	return PutItem{Namespace: "settings.general", Key: DefaultItemKey, Value: raw}
}

func TestPutListIsolation(t *testing.T) {
	withTestDB(t)

	revision, results := putItems(t, 1, generalItem(map[string]any{"queue": map[string]any{"maxConcurrent": 2}}))
	if revision == 0 || len(results) != 1 || results[0].Conflict {
		t.Fatalf("写入结果异常: revision=%d results=%+v", revision, results)
	}
	putItems(t, 2, generalItem(map[string]any{"queue": map[string]any{"maxConcurrent": 9}}))

	_, _, items, next, err := List(context.Background(), 1, 0, 0, 0)
	if err != nil {
		t.Fatalf("List 失败: %v", err)
	}
	if next != 0 || len(items) != 1 {
		t.Fatalf("用户隔离失败: next=%d items=%+v", next, items)
	}
	var value map[string]any
	if err := json.Unmarshal(items[0].Value, &value); err != nil {
		t.Fatalf("value 不是合法 JSON: %v", err)
	}
	queue, _ := value["queue"].(map[string]any)
	if queue["maxConcurrent"] != float64(2) {
		t.Fatalf("读到的不是本用户的值: %+v", value)
	}

	_, _, other, _, err := List(context.Background(), 2, 0, 0, 0)
	if err != nil {
		t.Fatalf("List 失败: %v", err)
	}
	if len(other) != 1 {
		t.Fatalf("另一个用户应只有自己的 1 条，得到 %d", len(other))
	}
}

func TestPutValidatesShape(t *testing.T) {
	withTestDB(t)

	cases := []struct {
		name string
		item PutItem
		want errs.Def
	}{
		{
			name: "未知命名空间",
			item: PutItem{Namespace: "settings.unknown", Key: DefaultItemKey, Value: json.RawMessage(`{}`)},
			want: errs.UserDataNamespaceInvalid,
		},
		{
			name: "非法条目键",
			item: PutItem{Namespace: "plugin.state", Key: "BAD KEY", Value: json.RawMessage(`{}`)},
			want: errs.UserDataKeyInvalid,
		},
		{
			name: "值不是对象",
			item: PutItem{Namespace: "settings.general", Key: DefaultItemKey, Value: json.RawMessage(`[]`)},
			want: errs.InvalidParam,
		},
		{
			name: "超过单行上限",
			item: PutItem{
				Namespace: "settings.indexTts",
				Key:       DefaultItemKey,
				Value:     json.RawMessage(`{"blob":"` + strings.Repeat("x", 9<<10) + `"}`),
			},
			want: errs.UserDataTooLarge,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := Put(context.Background(), 1, 0, []PutItem{tc.item})
			var def errs.Def
			if !errors.As(err, &def) || def.Code != tc.want.Code {
				t.Fatalf("期望错误码 %s，得到 %v", tc.want.Code, err)
			}
		})
	}
}

func TestPutConflictReturnsServerValue(t *testing.T) {
	withTestDB(t)

	_, first := putItems(t, 1, generalItem(map[string]any{"queue": map[string]any{"maxConcurrent": 1}}))
	base := first[0].Revision

	// 另一台设备先写入，服务端版本前进。
	putItems(t, 1, generalItem(map[string]any{"queue": map[string]any{"maxConcurrent": 2}}))

	item := generalItem(map[string]any{"queue": map[string]any{"maxConcurrent": 3}})
	item.BaseRevision = base
	_, results := putItems(t, 1, item)
	if len(results) != 1 || !results[0].Conflict || len(results[0].Value) == 0 {
		t.Fatalf("期望冲突并返回服务端值，得到 %+v", results)
	}

	// 以当前值为新 base 再写：应成功且不再冲突。
	item.BaseRevision = results[0].Revision
	_, results = putItems(t, 1, item)
	if results[0].Conflict {
		t.Fatalf("新 base 不应冲突: %+v", results)
	}
}

func TestPutQuota(t *testing.T) {
	withTestDB(t)
	conf.System().Set(db.UserDataMaxBytesKey, json.RawMessage("200"))
	t.Cleanup(func() {
		conf.System().Set(db.UserDataMaxBytesKey, json.RawMessage("4194304"))
	})

	payload := strings.Repeat("x", 120)
	if _, _, err := Put(context.Background(), 1, 0, []PutItem{
		{Namespace: "plugin.state", Key: "node:a", Value: json.RawMessage(`{"a":"` + payload + `"}`)},
	}); err != nil {
		t.Fatalf("首条写入不应超配额: %v", err)
	}
	// 两条各约 130 字节，合计超过 200：返回 E_QUOTA，且事务回滚（第二条不落库）。
	_, _, err := Put(context.Background(), 1, 0, []PutItem{
		{Namespace: "plugin.state", Key: "node:b", Value: json.RawMessage(`{"b":"` + payload + `"}`)},
	})
	var def errs.Def
	if !errors.As(err, &def) || def.Code != errs.UserDataQuotaExceeded.Code {
		t.Fatalf("期望配额错误，得到 %v", err)
	}
	_, _, items, _, listErr := List(context.Background(), 1, 0, 0, 0)
	if listErr != nil || len(items) != 1 {
		t.Fatalf("配额失败后不应写入新行: items=%d err=%v", len(items), listErr)
	}
	var value map[string]any
	_ = json.Unmarshal(items[0].Value, &value)
	if _, ok := value["a"]; !ok {
		t.Fatalf("回滚后原值应保留: %+v", value)
	}
}

func TestListPagination(t *testing.T) {
	withTestDB(t)

	for _, key := range []string{"node:a", "node:b", "node:c"} {
		if _, _, err := Put(context.Background(), 1, 0, []PutItem{
			{Namespace: "plugin.state", Key: key, Value: json.RawMessage(`{"enabled":true}`)},
		}); err != nil {
			t.Fatalf("写入 %s 失败: %v", key, err)
		}
	}

	revision, full, items, next, err := List(context.Background(), 1, 0, 0, 2)
	if err != nil {
		t.Fatalf("List 失败: %v", err)
	}
	if !full || revision == 0 || len(items) != 2 || next == 0 {
		t.Fatalf("首页结果异常: revision=%d full=%v items=%d next=%d", revision, full, len(items), next)
	}

	_, full, rest, next2, err := List(context.Background(), 1, 0, next, 2)
	if err != nil {
		t.Fatalf("List 失败: %v", err)
	}
	if full || len(rest) != 1 || next2 != 0 {
		t.Fatalf("续页结果异常: full=%v items=%d next=%d", full, len(rest), next2)
	}
}
