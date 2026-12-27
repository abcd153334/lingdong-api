package storageerr

import (
	"context"
	"fmt"
	"testing"

	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/storage"
)

func TestDefMapsStorageErrors(t *testing.T) {
	cases := []struct {
		err  error
		want errs.Def
	}{
		{storage.ErrObjectNotFound, errs.FileNotFound},
		{fmt.Errorf("open: %w", storage.ErrObjectNotFound), errs.FileNotFound},
		{storage.ErrNotConfigured, errs.StorageNotConfigured},
		{storage.ErrBackendGone, errs.StorageBackendMissing},
		{storage.ErrBackendMissing, errs.StorageBackendMissing},
		{storage.ErrBucketMissing, errs.StorageBackendMissing},
		{storage.ErrUnavailable, errs.StorageUnavailable},
		{storage.ErrTimeout, errs.StorageUnavailable},
		{storage.ErrObjectReadTimeout, errs.StorageUnavailable},
		{context.DeadlineExceeded, errs.StorageUnavailable},
	}
	for _, tc := range cases {
		got, ok := Def(tc.err)
		if !ok || got != tc.want {
			t.Fatalf("Def(%v) = (%+v, %v)，期望 %+v", tc.err, got, ok, tc.want)
		}
	}
	if _, ok := Def(fmt.Errorf("db: 连接失败")); ok {
		t.Fatal("未知错误不应被 storageerr 映射")
	}
	if _, ok := Def(nil); ok {
		t.Fatal("nil 不应被映射")
	}
}
