package storage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalStoreDeletePrunesEmptyParents(t *testing.T) {
	root := t.TempDir()
	st := &localStore{root: root}
	ctx := context.Background()
	keys := []string{"files/1/01TEST/01FILEA.png", "files/1/01TEST/01FILEB.png", "artifacts/1/2/3"}
	for _, k := range keys {
		if err := st.Put(ctx, k, strings.NewReader("x"), 1, "text/plain"); err != nil {
			t.Fatalf("Put %s 失败: %v", k, err)
		}
	}
	if err := st.Delete(ctx, keys[0]); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "files/1/01TEST")); err != nil {
		t.Fatalf("同目录仍有对象时不应删除父目录: %v", err)
	}
	if err := st.Delete(ctx, keys[1]); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "files/1/01TEST")); !os.IsNotExist(err) {
		t.Fatalf("最后一个对象删除后应清理空父目录: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "files")); !os.IsNotExist(err) {
		t.Fatalf("空目录应向上清理到根（保留根目录本身）: %v", err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("存储根目录必须保留: %v", err)
	}
	if err := st.Delete(ctx, keys[2]); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "artifacts")); !os.IsNotExist(err) {
		t.Fatalf("artifacts 空目录应被清理: %v", err)
	}
}
