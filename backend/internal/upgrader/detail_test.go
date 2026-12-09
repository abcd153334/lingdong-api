package upgrader

import (
	"context"
	"strings"
	"testing"

	"lingdong-api/internal/service/releaseupdate"
)

func TestTailBufferKeepsOnlyTail(t *testing.T) {
	b := newTailBuffer(8)
	_, _ = b.Write([]byte("123456"))
	_, _ = b.Write([]byte("7890"))
	if got := b.String(); got != "34567890" {
		t.Fatalf("应只保留最近 8 字节，实际 %q", got)
	}
}

func TestCmdErrorUsesScriptName(t *testing.T) {
	err := wrapCmdErrTail(context.Background(), "bash", []string{"/opt/app/deploy/scripts/upgrade.sh", "v3.1.1"}, 0, nil, "boom")
	if !strings.Contains(err.Error(), "upgrade.sh 失败") {
		t.Fatalf("错误应使用脚本名而不是完整 argv，实际 %q", err.Error())
	}
	if strings.Contains(err.Error(), "/opt/app") {
		t.Fatalf("错误不应包含完整路径，实际 %q", err.Error())
	}
}

func TestClassifyFailure(t *testing.T) {
	cases := []struct {
		name string
		tail string
		want string
	}{
		{"端口占用", "Error ... bind: address already in use", releaseupdate.CodePortConflict},
		{"PG 认证", `FATAL: password authentication failed for user "lingdong"`, releaseupdate.CodeDbAuthFailed},
		{"迁移失败", "apply migration failed: relation already exists", releaseupdate.CodeMigrationFailed},
		{"Docker 不可用", "Cannot connect to the Docker daemon at unix:///var/run/docker.sock", releaseupdate.CodeDockerUnavailable},
		{"磁盘满", "write /var/lib/docker: no space left on device", releaseupdate.CodeDiskLow},
		{"容器退出", "container exited with code 1", releaseupdate.CodeContainerExited},
		{"未知", "some unrelated failure", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyFailure(tc.tail); got != tc.want {
				t.Fatalf("classifyFailure(%q) = %q，期望 %q", tc.tail, got, tc.want)
			}
		})
	}
}
