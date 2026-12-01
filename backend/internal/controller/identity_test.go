package controller

import "testing"

// TestCurrentIdentitySource 锁住"版本号从哪来"的判定。
//
// 这条判据是整条版本发现链的地基：Source 判错，本地构建要么谎报版本、
// 要么被判成"无法识别"而永远不能更新。用例刻意只依赖 Version 的形状，
// 不依赖 buildinfo（那取决于测试二进制是谁编的，不可控）。
func TestCurrentIdentitySource(t *testing.T) {
	cases := []struct {
		version string
		wantSrc string
	}{
		{"v2.4.1", IdentitySourceLD},
		{"v2.4.1-3-gabc123-dirty", IdentitySourceLD},
		{"dev+180b1bd", IdentitySourceVCS},
		{"dev", IdentitySourceVCS},
		{"unknown", IdentitySourceNil},
		{"随便一个内部串", IdentitySourceNil},
	}
	for _, c := range cases {
		prev := Version
		Version = c.version
		got := CurrentIdentity()
		Version = prev

		if got.Source != c.wantSrc {
			t.Fatalf("Version=%q 的 Source = %q，期望 %q", c.version, got.Source, c.wantSrc)
		}
		if got.Version != c.version {
			t.Fatalf("Version 应原样保留，得到 %q", got.Version)
		}
	}
}

// TestCurrentIdentityEmptyFallsBack 守住"没注入时的兜底"。
//
// 有 buildinfo 就报 dev+短提交号（本地构建），没有才承认 unknown。
// 两种结果都合法，但**绝不能**是某个写死的 tag —— 那正是旧实现谎报 v2.3.0 的根因。
func TestCurrentIdentityEmptyFallsBack(t *testing.T) {
	prev := Version
	Version = ""
	got := CurrentIdentity()
	Version = prev

	switch got.Source {
	case IdentitySourceVCS:
		if got.Version == "" || got.Version == "unknown" {
			t.Fatalf("vcs 兜底应给出 dev+<sha>，得到 %q", got.Version)
		}
	case IdentitySourceNil:
		if got.Version != "unknown" {
			t.Fatalf("没有 buildinfo 时应为 unknown，得到 %q", got.Version)
		}
	default:
		t.Fatalf("空版本不应落到 %q（只有 vcs 或 none 两种可能）", got.Source)
	}
}
