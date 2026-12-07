package upgrader

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPromoteAndRestoreDeploy(t *testing.T) {
	root := t.TempDir()
	deploy := filepath.Join(root, "deploy")
	if err := os.MkdirAll(filepath.Join(deploy, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deploy, "scripts", "upgrade.sh"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deploy, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "VERSION"), []byte("v2.10.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tag := "v2.10.6"
	stagedRoot := filepath.Join(deploy, ".update", tag)
	stagedDeploy := filepath.Join(stagedRoot, "deploy")
	if err := os.MkdirAll(filepath.Join(stagedDeploy, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedRoot, "VERSION"), []byte(tag+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDeploy, "scripts", "upgrade.sh"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDeploy, ".env"), []byte("SECRET=staged\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := newAgentPlatform(&Params{RepoRoot: root, DeployDir: deploy})
	if err := a.backupDeploy(tag); err != nil {
		t.Fatal(err)
	}
	if err := a.promoteDeploy(tag, stagedDeploy); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(deploy, "scripts", "upgrade.sh")); string(got) != "new" {
		t.Fatalf("脚本未更新: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(deploy, ".env")); string(got) != "SECRET=1\n" {
		t.Fatalf(".env 被覆盖: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "VERSION")); string(got) != tag+"\n" {
		t.Fatalf("VERSION 未更新: %q", got)
	}

	if err := a.restoreDeploy(tag); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(deploy, "scripts", "upgrade.sh")); string(got) != "old" {
		t.Fatalf("回滚脚本未恢复: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "VERSION")); string(got) != "v2.10.5\n" {
		t.Fatalf("回滚 VERSION 未恢复: %q", got)
	}
}
