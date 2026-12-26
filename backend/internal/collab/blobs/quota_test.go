package blobs

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/storageusage"
)

func withBlobQuota(t *testing.T, storageMB int64) {
	t.Helper()
	conf.Load()
	prev := conf.System().All()
	conf.System().Set("group_discount", json.RawMessage(
		`{"default":{"discount":1000000,"storage_mb":`+jsonInt(storageMB)+`,"retention_days":30}}`))
	t.Cleanup(func() { conf.System().Reload(prev) })
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func seedQuotaProject(t *testing.T, gdb *gorm.DB) (uint64, string) {
	t.Helper()
	now := time.Now()
	token := strings.ToUpper(strconv.FormatInt(now.UnixNano(), 36))
	if len(token) > 16 {
		token = token[len(token)-16:]
	}
	u := &model.User{Username: "q" + token, PasswordHash: "x", Group: "default", AffCode: "a" + token}
	if err := gdb.Create(u).Error; err != nil {
		t.Fatalf("造用户失败: %v", err)
	}
	pid := "PQ" + token
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "quota-test", Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectMember{
		ProjectID: pid, UserID: u.ID, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建成员失败: %v", err)
	}
	return u.ID, pid
}

// TestPutPathQuotaEnforceAndAllowOver 守：
//   - 非豁免路径写后超配额回滚并返回 CanvasStorageQuota + QuotaError 数值；
//   - allow-over 仅用于在途任务产物，可超额落盘；
//   - 同路径替换按写后净额判定，旧 blob 释放被计入（不会误报）。
func TestPutPathQuotaEnforceAndAllowOver(t *testing.T) {
	gdb := blobTestDB(t)
	withBlobQuota(t, 1) // 1MB
	ctx := context.Background()
	svc := NewService(gdb)
	_, pid := seedQuotaProject(t, gdb)
	now := time.Now()
	blobA := strings.Repeat("1", 64)
	blobB := strings.Repeat("2", 64)
	for _, item := range []struct {
		sha  string
		size int64
	}{{blobA, 600 << 10}, {blobB, 600 << 10}} {
		if err := gdb.Create(&model.Blob{Sha256: item.sha, Size: item.size, Mime: "image/png", CreatedAt: now}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.PutPath(ctx, pid, "assets/a.png", "file", blobA, 1, 0); err != nil {
		t.Fatalf("额度内写入应成功: %v", err)
	}
	// 600KB + 600KB > 1MB：拒绝并回滚路径。
	_, err := svc.PutPath(ctx, pid, "assets/b.png", "file", blobB, 1, 0)
	if !errors.Is(err, storageusage.ErrQuotaExceeded) {
		t.Fatalf("超额写入应返回 ErrQuotaExceeded，实际 %v", err)
	}
	if !errors.Is(err, errs.CanvasStorageQuota) {
		t.Fatalf("错误应映射为 CanvasStorageQuota，实际 %v", err)
	}
	var qe *storageusage.QuotaError
	// 写后用量 = 600KB + 600KB；Need 只在预检（PreflightUpload）时给出。
	if !errors.As(err, &qe) || qe.Quota != 1<<20 || qe.Used != 2*(600<<10) || qe.Over != 2*(600<<10)-(1<<20) {
		t.Fatalf("QuotaError 数值不正确: %+v", qe)
	}
	msg := storageusage.FormatQuotaMessage(err, 0)
	if !strings.Contains(msg, "已用") || !strings.Contains(msg, "超出套餐容量") {
		t.Fatalf("超额动态文案应含已用与超出容量，实际 %q", msg)
	}
	var pathCount int64
	gdb.Model(&model.WorkspacePath{}).Where("project_id = ? AND path = ?", pid, "assets/b.png").Count(&pathCount)
	if pathCount != 0 {
		t.Fatalf("配额拒绝必须回滚路径写入，实际残留 %d", pathCount)
	}

	// allow-over：在途任务产物允许超额落盘。
	if _, err := svc.PutPathAllowOverQuota(ctx, pid, "assets/b.png", "file", blobB, 1, 0); err != nil {
		t.Fatalf("allow-over 应允许在途产物入库: %v", err)
	}
	// 超额状态下新路径仍拒绝。
	blobC := strings.Repeat("3", 64)
	if err := gdb.Create(&model.Blob{Sha256: blobC, Size: 10, Mime: "image/png", CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutPath(ctx, pid, "assets/c.png", "file", blobC, 1, 0); !errors.Is(err, storageusage.ErrQuotaExceeded) {
		t.Fatalf("超额状态下新增路径应被拒绝，实际 %v", err)
	}
	// 写后用量 1.2MB > 1MB，但将 b 替换为 a 后净额回到 600KB：写后校验不应误报。
	if _, err := svc.PutPath(ctx, pid, "assets/b.png", "file", blobA, 1, 0); err != nil {
		t.Fatalf("同路径替换为更小的净额应通过: %v", err)
	}
	// 替换释放后新增小文件回到额度内：应通过。
	if _, err := svc.PutPath(ctx, pid, "assets/c.png", "file", blobC, 1, 0); err != nil {
		t.Fatalf("释放后新增小文件应通过: %v", err)
	}
}

// TestProjectUploadPendingLifecycle 守两步上传的待绑定账本生命周期：
// 预留即计入额度、路径绑定清 pending、替换/删除即时释放、内部运行态不计 pending/用户配额但有上限。
func TestProjectUploadPendingLifecycle(t *testing.T) {
	gdb := blobTestDB(t)
	prevDB := db.DB
	db.DB = gdb
	t.Cleanup(func() { db.DB = prevDB })
	withBlobQuota(t, 1) // 1MB
	ctx := context.Background()
	svc := NewService(gdb)
	uid, pid := seedQuotaProject(t, gdb)
	now := time.Now()
	blobA := strings.Repeat("a", 64)
	blobB := strings.Repeat("b", 64)
	for _, item := range []struct {
		sha  string
		size int64
	}{{blobA, 400 << 10}, {blobB, 500 << 10}} {
		if err := gdb.Create(&model.Blob{Sha256: item.sha, Size: item.size, Mime: "image/png", CreatedAt: now}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 1) 预留 400KB：未绑定也算入配额，第二次 700KB 预留超限。
	pendingID, err := svc.ReserveProjectUpload(ctx, pid, uid, 400<<10)
	if err != nil || pendingID == "" {
		t.Fatalf("首笔预留失败: id=%q err=%v", pendingID, err)
	}
	if _, err := svc.ReserveProjectUpload(ctx, pid, uid, 700<<10); !errors.Is(err, storageusage.ErrQuotaExceeded) {
		t.Fatalf("未绑定预留应占用额度并拒绝下一笔: %v", err)
	}
	if err := storageusage.AttachUploadPendingBlob(ctx, gdb, pendingID, blobA, 400<<10); err != nil {
		t.Fatalf("回填 pending blob 失败: %v", err)
	}
	// 2) 路径绑定清 pending，转为 live 计费。
	if _, err := svc.PutPath(ctx, pid, "assets/a.png", "file", blobA, uid, 0); err != nil {
		t.Fatalf("绑定路径失败: %v", err)
	}
	var pendingCount int64
	gdb.Model(&model.ProjectUploadPending{}).Where("project_id = ?", pid).Count(&pendingCount)
	if pendingCount != 0 {
		t.Fatalf("路径绑定后 pending 应清除，实际 %d", pendingCount)
	}
	sn, err := storageusage.Snapshot(ctx, uid)
	if err != nil {
		t.Fatalf("Snapshot 失败: %v", err)
	}
	if sn.Projects.BillableBytes != 400<<10 || sn.Projects.PendingBytes != 0 {
		t.Fatalf("绑定后应只按 live 计费: %+v", sn)
	}
	// 3) 新上传 500KB 预留 + 绑定，再替换路径为旧 blob：净额即时下降。
	pendingB, err := svc.ReserveProjectUpload(ctx, pid, uid, 500<<10)
	if err != nil {
		t.Fatalf("第二笔预留失败: %v", err)
	}
	if err := storageusage.AttachUploadPendingBlob(ctx, gdb, pendingB, blobB, 500<<10); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutPath(ctx, pid, "assets/b.png", "file", blobB, uid, 0); err != nil {
		t.Fatalf("绑定第二个 blob 失败: %v", err)
	}
	if _, err := svc.PutPath(ctx, pid, "assets/b.png", "file", blobA, uid, 0); err != nil {
		t.Fatalf("替换为更小 blob 失败: %v", err)
	}
	sn, err = storageusage.Snapshot(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if sn.Projects.BillableBytes != 400<<10 || sn.Projects.PendingBytes != 0 {
		t.Fatalf("替换后应立即释放旧 blob（按去重 live 计）: %+v", sn)
	}
	// 4) 内部运行态：不计入 pending/billable，但超过内部上限被拒。
	if _, err := svc.PutPath(ctx, pid, ".agent/sessions/a.jsonl", "file", blobA, uid, 0); err != nil {
		t.Fatalf("额度内内部路径应允许: %v", err)
	}
	blobHuge := strings.Repeat("c", 64)
	if err := gdb.Create(&model.Blob{Sha256: blobHuge, Size: storageusage.MaxProjectInternalBytes + 1, Mime: "application/octet-stream", CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	_, err = svc.PutPath(ctx, pid, ".agent/sessions/huge.jsonl", "file", blobHuge, uid, 0)
	var quotaDef errs.Def
	if !errors.As(err, &quotaDef) || quotaDef.Code != errs.CanvasStorageQuota.Code {
		t.Fatalf("内部运行态超上限应返回容量不足错误，实际 %v", err)
	}
}

// TestPutPathDisabledBlocksBillableButNotInternal 守：storage_mb=0 时非豁免路径返回 StorageDisabled，
// .agent/** 与 project.json 不被阻断。
func TestPutPathDisabledBlocksBillableButNotInternal(t *testing.T) {
	gdb := blobTestDB(t)
	withBlobQuota(t, 0)
	ctx := context.Background()
	svc := NewService(gdb)
	_, pid := seedQuotaProject(t, gdb)
	now := time.Now()
	blobA := strings.Repeat("4", 64)
	if err := gdb.Create(&model.Blob{Sha256: blobA, Size: 10, Mime: "text/plain", CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	_, err := svc.PutPath(ctx, pid, "assets/a.txt", "file", blobA, 1, 0)
	if !errors.Is(err, storageusage.ErrStorageDisabled) || !errors.Is(err, errs.StorageDisabled) {
		t.Fatalf("未开通时非豁免路径应返回 ErrStorageDisabled/StorageDisabled，实际 %v", err)
	}
	if _, err := svc.PutPath(ctx, pid, ".agent/sessions/a.jsonl", "file", blobA, 1, 0); err != nil {
		t.Fatalf("内部运行时路径不应被配额阻断: %v", err)
	}
	if _, err := svc.PutPathSkipQuota(ctx, pid, "project.json", "file", blobA, 1, 0); err != nil {
		t.Fatalf("服务端投影不写配额校验: %v", err)
	}
}
