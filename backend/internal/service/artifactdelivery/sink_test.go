package artifactdelivery

import (
	"context"
	"errors"
	"testing"

	"lingdong-api/internal/service/storage"
)

func TestClassifyStorageError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		kind ErrorKind
	}{
		{"未配置", storage.ErrNotConfigured, StorageConfig},
		{"后端移除", storage.ErrBackendGone, StorageConfig},
		{"缺桶", storage.ErrBucketMissing, StorageConfig},
		{"超时", storage.ErrTimeout, StorageTransient},
		{"不可用", storage.ErrUnavailable, StorageTransient},
		{"取消", context.Canceled, Cancelled},
		{"长度缺失", storage.ErrNeedLength, StoragePermanent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ClassifyStorageError(c.err)
			if KindOf(got) != c.kind {
				t.Fatalf("分类应为 %s，实际 %s（%v）", c.kind, KindOf(got), got)
			}
		})
	}
	if got := ClassifyStorageError(nil); got != nil {
		t.Fatalf("nil 应返回 nil，实际 %v", got)
	}
}

func TestIsRetryableAndPermanent(t *testing.T) {
	if !IsRetryable(ClassifyStorageError(storage.ErrNotConfigured)) {
		t.Fatal("存储未配置应保持可重试")
	}
	if IsRetryable(ClassifyStorageError(storage.ErrNeedLength)) {
		t.Fatal("存储参数错误不应重试")
	}
	if !IsPermanent(ClassifyStorageError(storage.ErrNeedLength)) {
		t.Fatal("存储参数错误应判永久")
	}
	if KindOf(errors.New("unknown")) != SourceTransient {
		t.Fatal("未知错误应按瞬时处理，避免误判永久失败")
	}
}

func TestArtifactPathAndName(t *testing.T) {
	if got := ArtifactPath("assets/generated", "task-1", 0, "image/png"); got != "assets/generated/task-1-1.png" {
		t.Fatalf("路径不符: %q", got)
	}
	if got := ArtifactPath("", "t", 2, "video/mp4"); got != "assets/generated/t-3.mp4" {
		t.Fatalf("默认输出目录不符: %q", got)
	}
	if got := ArtifactNameWithExt("https://cdn.example/a/b", 9, "image/png"); got != "b.png" {
		t.Fatalf("文件名应补后缀: %q", got)
	}
	if got := ArtifactNameWithExt("https://cdn.example/a/b.mp4", 9, "video/mp4"); got != "b.mp4" {
		t.Fatalf("已有后缀不应重复补: %q", got)
	}
}
