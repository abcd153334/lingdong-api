package adapters

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestOverrideKeysMatchStruct 锁住「结构体字段 ↔ 允许子键」的一致性。
//
// 只冻结结构体没用：真正会让运营保存失败的是 *OverrideKeyOrder 与 json tag
// 不同步（例如给结构体加了字段，却忘了加进 order，前端就永远写不出这个键）。
//
// 两个方向都要判：
//   - 枚举里的键必须在结构体里存在（否则前端提示一个解码必炸的键）；
//   - 结构体的键必须要么在枚举里、要么显式登记为**废弃**（否则新增字段
//     悄悄对运营不可见，而它明明被解析）。
//
// 废弃键（upstream_model）是唯一豁免：保留字段只为让历史配置通过
// DisallowUnknownFields 严格解码，不暴露、也不参与解析。
func TestOverrideKeysMatchStruct(t *testing.T) {
	cases := []struct {
		name  string
		typ   reflect.Type
		order []string
	}{
		{"duomi", reflect.TypeOf(duomiOverride{}), duomiOverrideKeyOrder},
		{"grsai", reflect.TypeOf(grsaiOverride{}), grsaiOverrideKeyOrder},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tags := make([]string, 0, c.typ.NumField())
			tagSet := map[string]bool{}
			for i := 0; i < c.typ.NumField(); i++ {
				name := strings.Split(c.typ.Field(i).Tag.Get("json"), ",")[0]
				if name == "" || name == "-" {
					continue
				}
				tags = append(tags, name)
				tagSet[name] = true
			}
			allowed := map[string]bool{}
			for _, k := range c.order {
				allowed[k] = true
				if !tagSet[k] {
					t.Fatalf("允许子键 %q 在结构体里不存在（前端会写一个解码必炸的键）", k)
				}
			}
			for _, name := range tags {
				if allowed[name] || deprecatedOverrideKeys[name] {
					continue
				}
				t.Fatalf("结构体字段 %q 既不在允许子键里、也未登记为废弃：运营永远写不出它（all=%v）", name, c.order)
			}
		})
	}
}

// TestGeneratedOptionsSchemaIsUpToDate 是跨端契约的硬门禁。
//
// 改了 options_schema.go 却忘了重新生成前端常量时，这里红；
// 没有它，漂移只会在线上第一个请求暴露（2026-11-04 fixed_tier 事故）。
func TestGeneratedOptionsSchemaIsUpToDate(t *testing.T) {
	want, err := RenderOptionsSchemaTS()
	if err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	// internal/relay/adapters → 仓库根 → web/src/lib
	path := filepath.Join("..", "..", "..", "..", "web", "src", "lib", "adapterOptions.gen.ts")
	got, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		t.Skip("前端目录不存在（后端独立构建），跳过生成物比对")
	}
	if err != nil {
		t.Fatalf("读取生成物失败: %v", err)
	}
	// 行尾归一化：Windows 检出会把文件写成 CRLF（core.autocrlf），而生成器只输出 LF。
	// 不归一化时，Windows 上每次 clone 这条门禁都会假红（Linux/CI 无此问题）。
	// 这里只抹掉行尾差异，真正的字段漂移仍逐字节比对，判据不变。
	got = bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n"))
	if !bytes.Equal(got, want) {
		t.Fatal("前端常量已过期：请在 backend 目录运行 go run ./cmd/dump-adapter-options 并提交")
	}
}

// TestDefaultMetadataAllowIsSubsetOfKnown 保证「默认放行」里的键都是已知键。
//
// 默认清单里出现一个未知键时，后端会因为 metadata_allow 里的未知名整段拒绝，
// 而前端仍显示勾选状态 —— 又一类"界面看着对、保存就 400"。
func TestDefaultMetadataAllowIsSubsetOfKnown(t *testing.T) {
	for _, k := range duomiDefaultMetadataAllow {
		if !duomiMetadataKnown(k) {
			t.Fatalf("默认放行清单含未知键 %q", k)
		}
	}
}
