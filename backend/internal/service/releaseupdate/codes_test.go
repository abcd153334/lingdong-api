package releaseupdate

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strings"
	"testing"
)

// codeScopeRe 匹配注释末尾的"谁写"标记，例如 `[dev,agent]` / `[backend]`。
var codeScopeRe = regexp.MustCompile(`\[((?:dev|agent|backend)(?:,(?:dev|agent|backend))*)\]`)

// codeConsts 从源码里取 codes.go 中所有 Code* 常量及其文档注释。
//
// 用 AST 而不是手写清单：手写清单会在"加了常量忘了登记"时仍然通过，那就白测了。
func codeConsts(t *testing.T) (names []string, docs map[string]string, values map[string]string) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "codes.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("解析 codes.go 失败: %v", err)
	}
	docs = map[string]string{}
	values = map[string]string{}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Code") {
					continue
				}
				names = append(names, n.Name)
				doc := ""
				// 块内每条常量各带一段文档注释；只有首条会同时挂在 GenDecl 上。
				if i == 0 && vs.Doc != nil {
					doc = vs.Doc.Text()
				} else if vs.Comment != nil {
					doc = vs.Comment.Text()
				}
				docs[n.Name] = doc
				if i < len(vs.Values) {
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok {
						values[n.Name] = strings.Trim(lit.Value, `"`)
					}
				}
			}
		}
	}
	if len(names) == 0 {
		t.Fatal("codes.go 里没有找到任何 Code* 常量")
	}
	return names, docs, values
}

// TestCodeConstantsMatchAllCodes 守住"常量块与 AllCodes() 是同一份清单"。
//
// 两处不同步的症状很隐蔽：新码能写进库，但契约测试与前端校验都看不到它。
func TestCodeConstantsMatchAllCodes(t *testing.T) {
	names, _, _ := codeConsts(t)
	all := AllCodes()
	if len(names) != len(all) {
		t.Fatalf("codes.go 声明了 %d 个 Code* 常量，AllCodes() 返回 %d 个：两处必须同步", len(names), len(all))
	}

	declared := map[string]bool{}
	for _, n := range names {
		declared[n] = true
	}
	// AllCodes 只能引用上面声明过的常量，且每个常量恰好出现一次。
	seen := map[string]bool{}
	for _, v := range all {
		if v == "" {
			t.Fatal("AllCodes() 里有空值")
		}
		if seen[v] {
			t.Fatalf("AllCodes() 里 %q 重复出现", v)
		}
		seen[v] = true
	}
	// 反查：每个声明的常量都必须出现在 AllCodes() 里。
	_, _, values := codeConsts(t)
	for _, n := range names {
		if !seen[values[n]] {
			t.Fatalf("常量 %s（%q）没有被 AllCodes() 收录", n, values[n])
		}
	}
	if len(declared) != len(seen) {
		t.Fatalf("常量集合与 AllCodes() 集合大小不一致：%d vs %d", len(declared), len(seen))
	}
}

// TestCodeConstantsAreUnique 守住字面量不重复。
//
// 重复的后果：同一个故障可以用两个名字写进库，统计与前端查表都会漏一半。
func TestCodeConstantsAreUnique(t *testing.T) {
	names, _, values := codeConsts(t)
	byValue := map[string]string{}
	for _, n := range names {
		v := values[n]
		if v == "" {
			t.Fatalf("%s 没有字符串字面量值", n)
		}
		if prev, dup := byValue[v]; dup {
			t.Fatalf("%q 同时被 %s 与 %s 使用", v, prev, n)
		}
		byValue[v] = n
	}
}

// TestCodeConstantsHaveScope 守住"每个码都写清谁写"。
//
// 没有 scope 注释的码，过半年没人知道该在哪一侧实现它，于是被两侧都实现一遍
// （这正是 dev_dirty_worktree / dirty_worktree 分裂的成因）。
func TestCodeConstantsHaveScope(t *testing.T) {
	names, docs, _ := codeConsts(t)
	for _, n := range names {
		doc := docs[n]
		if strings.TrimSpace(doc) == "" {
			t.Fatalf("%s 缺少文档注释（要说明什么条件下写、哪一侧写）", n)
		}
		if !codeScopeRe.MatchString(doc) {
			t.Fatalf("%s 的注释缺少 scope 标记 [dev] / [agent] / [backend] / [dev,agent]：%q", n, doc)
		}
	}
}
