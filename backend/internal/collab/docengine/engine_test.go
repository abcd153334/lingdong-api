package docengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type goldenFixture struct {
	YjsVersion string       `json:"yjsVersion"`
	Cases      []goldenCase `json:"cases"`
}

type goldenCase struct {
	Name        string         `json:"name"`
	Updates     []string       `json:"updates"`
	StateVector string         `json:"stateVector"`
	Expected    goldenExpected `json:"expected"`
	TextSha256  string         `json:"expectedTextSha256"`
}

type goldenExpected struct {
	Maps  map[string]json.RawMessage `json:"maps"`
	Texts map[string]string          `json:"texts"`
}

func loadGolden(t *testing.T) []goldenCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "yjs_golden.json"))
	if err != nil {
		t.Fatalf("读取黄金夹具失败: %v", err)
	}
	var fx goldenFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("解析黄金夹具失败: %v", err)
	}
	if len(fx.Cases) == 0 {
		t.Fatal("黄金夹具为空")
	}
	return fx.Cases
}

func decodeUpdates(t *testing.T, c goldenCase) [][]byte {
	t.Helper()
	out := make([][]byte, 0, len(c.Updates))
	for i, h := range c.Updates {
		b, err := hex.DecodeString(h)
		if err != nil {
			t.Fatalf("%s[%d] hex 非法: %v", c.Name, i, err)
		}
		out = append(out, b)
	}
	return out
}

func normalizeJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("解析 JSON 失败: %v (%s)", err, string(raw))
	}
	return v
}

func assertCaseState(t *testing.T, c goldenCase, e *YgoEngine) {
	t.Helper()
	for name, wantRaw := range c.Expected.Maps {
		gotRaw, err := e.MapJSON(name)
		if err != nil {
			t.Fatalf("%s map %s 读取失败: %v", c.Name, name, err)
		}
		got := normalizeJSON(t, gotRaw)
		want := normalizeJSON(t, wantRaw)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s map %s 不一致\n got: %s\nwant: %s", c.Name, name, string(gotRaw), string(wantRaw))
		}
	}
	for name, want := range c.Expected.Texts {
		if got := e.Text(name); got != want {
			t.Fatalf("%s text %s 不一致\n got: %q\nwant: %q", c.Name, name, got, want)
		}
	}
	if c.TextSha256 != "" {
		sum := sha256.Sum256([]byte(e.Text("caption")))
		if hex.EncodeToString(sum[:]) != c.TextSha256 {
			t.Fatalf("%s 大文本哈希不一致", c.Name)
		}
	}
	wantSV, err := hex.DecodeString(c.StateVector)
	if err != nil {
		t.Fatalf("%s stateVector hex 非法: %v", c.Name, err)
	}
	if gotSV := e.EncodeStateVector(); !reflect.DeepEqual(gotSV, wantSV) {
		t.Fatalf("%s stateVector 与 JS yjs 编码不一致\n got: %s\nwant: %s",
			c.Name, hex.EncodeToString(gotSV), c.StateVector)
	}
}

func TestYjsGoldenConformance(t *testing.T) {
	for _, c := range loadGolden(t) {
		c := c
		t.Run(c.Name, func(t *testing.T) {
			updates := decodeUpdates(t, c)

			// 1) 顺序应用，并用返回的规范化增量重建第二个引擎，验证两路收敛。
			e1 := NewYgoEngine(0)
			defer e1.Destroy()
			e2 := NewYgoEngine(0)
			defer e2.Destroy()
			for i, u := range updates {
				delta, err := e1.ApplyUpdate(u)
				if err != nil {
					t.Fatalf("顺序应用第 %d 条失败: %v", i, err)
				}
				if delta != nil {
					if _, err := e2.ApplyUpdate(delta); err != nil {
						t.Fatalf("应用返回增量第 %d 条失败: %v", i, err)
					}
				}
			}
			assertCaseState(t, c, e1)
			if len(updates) > 0 {
				assertCaseState(t, c, e2)
			}

			// 2) 乱序 + 重复应用：无依赖先到必须缓冲，重复必须幂等。
			rev := NewYgoEngine(0)
			defer rev.Destroy()
			for i := len(updates) - 1; i >= 0; i-- {
				if _, err := rev.ApplyUpdate(updates[i]); err != nil {
					t.Fatalf("乱序应用第 %d 条失败: %v", i, err)
				}
				if _, err := rev.ApplyUpdate(updates[i]); err != nil {
					t.Fatalf("重复应用第 %d 条失败: %v", i, err)
				}
			}
			assertCaseState(t, c, rev)

			// 3) 快照 + 后续增量恢复。
			split := len(updates) / 2
			first := NewYgoEngine(0)
			defer first.Destroy()
			for i := 0; i < split; i++ {
				if _, err := first.ApplyUpdate(updates[i]); err != nil {
					t.Fatalf("构建快照前半段失败: %v", err)
				}
			}
			snap := first.Snapshot()
			loaded := NewYgoEngine(0)
			defer loaded.Destroy()
			if err := loaded.Load(snap, updates[split:]); err != nil {
				t.Fatalf("快照恢复失败: %v", err)
			}
			if len(updates) > 1 {
				assertCaseState(t, c, loaded)
			}

			// 4) stateVector diff 补齐。
			subset := NewYgoEngine(0)
			defer subset.Destroy()
			for i := 0; i < split; i++ {
				if _, err := subset.ApplyUpdate(updates[i]); err != nil {
					t.Fatalf("构建 diff 基线失败: %v", err)
				}
			}
			full := NewYgoEngine(0)
			defer full.Destroy()
			for _, u := range updates {
				if _, err := full.ApplyUpdate(u); err != nil {
					t.Fatalf("构建全量文档失败: %v", err)
				}
			}
			diff, err := full.EncodeDiff(subset.EncodeStateVector())
			if err != nil {
				t.Fatalf("编码 diff 失败: %v", err)
			}
			if len(diff) > 0 {
				if _, err := subset.ApplyUpdate(diff); err != nil {
					t.Fatalf("应用 diff 失败: %v", err)
				}
			}
			if len(updates) > 1 {
				assertCaseState(t, c, subset)
			}
		})
	}
}

func TestApplyUpdateRejectsInvalidAndOversize(t *testing.T) {
	e := NewYgoEngine(64)
	defer e.Destroy()
	if _, err := e.ApplyUpdate([]byte{0xff, 0xff, 0xff, 0xff, 0x01, 0x02}); !errors.Is(err, ErrInvalidUpdate) {
		t.Fatalf("期望 ErrInvalidUpdate，实际: %v", err)
	}
	if _, err := e.ApplyUpdate(make([]byte, 128)); !errors.Is(err, ErrUpdateTooLarge) {
		t.Fatalf("期望 ErrUpdateTooLarge，实际: %v", err)
	}
	if _, err := e.ApplyUpdate(nil); !errors.Is(err, ErrEmptyUpdate) {
		t.Fatalf("期望 ErrEmptyUpdate，实际: %v", err)
	}
	if _, err := e.EncodeDiff([]byte{0xff}); !errors.Is(err, ErrInvalidStateVector) {
		t.Fatalf("期望 ErrInvalidStateVector，实际: %v", err)
	}
	if _, err := e.ApplyUpdate([]byte{0xff, 0xff, 0xff, 0xff}); err == nil {
		t.Fatal("非法更新必须失败")
	}
}

func TestDuplicateAndEmptyUpdateAreNoop(t *testing.T) {
	c := loadGolden(t)[0]
	updates := decodeUpdates(t, c)
	e := NewYgoEngine(0)
	defer e.Destroy()
	if _, err := e.ApplyUpdate(updates[0]); err != nil {
		t.Fatalf("首次应用失败: %v", err)
	}
	delta, err := e.ApplyUpdate(updates[0])
	if err != nil {
		t.Fatalf("重复应用失败: %v", err)
	}
	if len(delta) != 0 {
		t.Fatalf("重复更新应返回空增量，实际 %d 字节", len(delta))
	}
}

func TestDestroyIsIdempotentAndBlocksUse(t *testing.T) {
	e := NewYgoEngine(0)
	e.Destroy()
	e.Destroy()
	if _, err := e.ApplyUpdate([]byte{1}); !errors.Is(err, ErrEngineDestroyed) {
		t.Fatalf("销毁后应用应返回 ErrEngineDestroyed，实际: %v", err)
	}
	if e.Snapshot() != nil {
		t.Fatal("销毁后快照应为空")
	}
}
