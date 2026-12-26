package storageusage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

const storageUsageTestSchema = "ld_test_storageusage"

func withStorageUsageDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + storageUsageTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+storageUsageTestSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.User{}, &model.LongTermFile{}, &model.CanvasProject{}, &model.ProjectMember{},
		&model.Blob{}, &model.ProjectBlob{}, &model.ProjectUploadPending{}, &model.WorkspacePath{}, &model.ProjectOutput{},
		&model.ProjectChatMessage{}, &model.Upload{}, &model.File{},
		&model.DocSnapshot{}, &model.DocUpdate{}, &model.TaskOutbox{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + storageUsageTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func withQuotaConfig(t *testing.T, storageMB, retentionDays int64) {
	t.Helper()
	conf.Load()
	prev := conf.System().All()
	t.Cleanup(func() { conf.System().Reload(prev) })
	raw := fmt.Sprintf(`{"default":{"discount":1000000,"storage_mb":%d,"retention_days":%d}}`, storageMB, retentionDays)
	conf.System().Set("group_discount", json.RawMessage(raw))
}

func seedUsageUser(t *testing.T, gdb *gorm.DB) uint64 {
	t.Helper()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	u := &model.User{Username: "su" + suffix, PasswordHash: "x", Group: "default", AffCode: "suaff" + suffix}
	if err := gdb.Create(u).Error; err != nil {
		t.Fatalf("造用户失败: %v", err)
	}
	return u.ID
}

func shaOf(ch string) string { return strings.Repeat(ch, 64) }

func addBlob(t *testing.T, gdb *gorm.DB, sha string, size int64) {
	t.Helper()
	now := time.Now().UTC()
	if err := gdb.Create(&model.Blob{
		Sha256: sha, Size: size, Mime: "application/octet-stream", CreatedAt: now, LastUsedAt: now,
	}).Error; err != nil {
		t.Fatalf("造 blob 失败: %v", err)
	}
}

// TestSnapshotDerivesUsageByOriginAndProjectBlobs 守唯一公式与全部分组口径：
// 长期按 origin 分组；项目排除 .agent/.preview/project.json、归档输出与已删聊天附件，
// 同 blob 多路径/输出/聊天引用只计一次；Y.Doc 与临时区只展示不计配额。
func TestSnapshotDerivesUsageByOriginAndProjectBlobs(t *testing.T) {
	gdb := withStorageUsageDB(t)
	withQuotaConfig(t, 10, 30)
	uid := seedUsageUser(t, gdb)
	ctx := context.Background()
	now := time.Now().UTC()

	// 长期文件：三类活跃 + 一条过期未清理。
	ltRows := []model.LongTermFile{
		{ID: "LT1", UserID: uid, SizeBytes: 100, Origin: model.LongTermOriginMediaLibrary, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)},
		{ID: "LT2", UserID: uid, SizeBytes: 200, Origin: model.LongTermOriginChatAttachment, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)},
		{ID: "LT3", UserID: uid, SizeBytes: 300, Origin: model.LongTermOriginOpenAPI, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)},
		{ID: "LT4", UserID: uid, SizeBytes: 50, Origin: model.LongTermOriginOpenAPI, CreatedAt: now, ExpiresAt: now.Add(-time.Hour)},
	}
	if err := gdb.Create(&ltRows).Error; err != nil {
		t.Fatalf("造长期文件失败: %v", err)
	}

	// 项目：owner=uid。
	const pid = "PRJUSAGE1"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "用量项目", Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("造项目失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectMember{
		ProjectID: pid, UserID: uid, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	bA, bInternal, bProjectJSON, bArchived, bChat, bDeletedChat :=
		shaOf("a"), shaOf("b"), shaOf("c"), shaOf("d"), shaOf("e"), shaOf("f")
	addBlob(t, gdb, bA, 1000)
	addBlob(t, gdb, bInternal, 500)
	addBlob(t, gdb, bProjectJSON, 400)
	addBlob(t, gdb, bArchived, 250)
	addBlob(t, gdb, bChat, 300)
	addBlob(t, gdb, bDeletedChat, 700)

	paths := []model.WorkspacePath{
		{ProjectID: pid, Path: "assets/a.png", Kind: "asset", BlobID: bA, Version: 1, UpdatedAt: now},
		{ProjectID: pid, Path: "assets/copy.png", Kind: "asset", BlobID: bA, Version: 1, UpdatedAt: now}, // 同 blob 多路径只计一次
		{ProjectID: pid, Path: ".AGENT/sessions/s.jsonl", Kind: "file", BlobID: bInternal, Version: 1, UpdatedAt: now},
		{ProjectID: pid, Path: "project.json", Kind: "file", BlobID: bProjectJSON, Version: 1, UpdatedAt: now},
	}
	if err := gdb.Create(&paths).Error; err != nil {
		t.Fatalf("造路径失败: %v", err)
	}
	archived := now.Add(-time.Hour)
	if err := gdb.Create(&model.ProjectOutput{
		ProjectID: pid, NodeID: "n1", Port: "image", BlobID: bArchived, Version: 1, AppliedAt: now, ArchivedAt: &archived,
	}).Error; err != nil {
		t.Fatal(err)
	}
	// 活跃输出复用同一 blob：仍只计一次且可计费。
	if err := gdb.Create(&model.ProjectOutput{
		ProjectID: pid, NodeID: "n2", Port: "image", BlobID: bA, Version: 1, AppliedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	deletedAt := now
	chatRows := []model.ProjectChatMessage{
		{ID: "CM1", ProjectID: pid, Seq: 1, SenderID: uid, Kind: "file",
			Attachments: model.JSON(fmt.Sprintf(`[{"blobId":"%s","mime":"image/png","size":300}]`, bChat)), CreatedAt: now},
		{ID: "CM2", ProjectID: pid, Seq: 2, SenderID: uid, Kind: "file", DeletedAt: &deletedAt,
			Attachments: model.JSON(fmt.Sprintf(`[{"blobId":"%s","mime":"image/png","size":700}]`, bDeletedChat)), CreatedAt: now},
	}
	if err := gdb.Create(&chatRows).Error; err != nil {
		t.Fatalf("造聊天消息失败: %v", err)
	}
	// Y.Doc 数据库占用（仅展示）。
	if err := gdb.Create(&model.DocSnapshot{ProjectID: pid, Version: 1, State: make([]byte, 10), CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.DocUpdate{ProjectID: pid, Seq: 1, Update: make([]byte, 20), CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	// 临时区：一条活跃上传 + 一条过期；一条可读产物 + 一条过期产物。
	if err := gdb.Create(&model.Upload{ID: "UP1", UserID: uid, SizeBytes: 111, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.Upload{ID: "UP2", UserID: uid, SizeBytes: 222, CreatedAt: now, ExpiresAt: now.Add(-time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)
	if err := gdb.Create(&model.File{UserID: uid, SizeBytes: 333, CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.File{UserID: uid, SizeBytes: 444, ExpiresAt: &future, CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.File{UserID: uid, SizeBytes: 555, ExpiresAt: &past, CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}

	sn, err := Snapshot(ctx, uid)
	if err != nil {
		t.Fatalf("Snapshot 失败: %v", err)
	}
	if !sn.Enabled || sn.State != StateOK || sn.QuotaMB != 10 || sn.RetentionDays != 30 {
		t.Fatalf("策略快照不正确: %+v", sn)
	}
	if sn.LongTerm.UsedBytes != 600 || sn.LongTerm.FileCount != 3 ||
		sn.LongTerm.MediaLibraryBytes != 100 || sn.LongTerm.ChatAttachmentBytes != 200 ||
		sn.LongTerm.OpenAPIBytes != 300 || sn.LongTerm.ExpiredPendingBytes != 50 {
		t.Fatalf("长期分来源统计不正确: %+v", sn.LongTerm)
	}
	// 可计费：bA 1000 + 聊天 bChat 300 = 1300；总占用：+ internal 500 + project.json 400 = 2200.
	if sn.Projects.BillableBytes != 1300 || sn.Projects.UsedBytes != 2200 ||
		sn.Projects.InternalBytes != 900 || sn.Projects.BlobCount != 4 || sn.Projects.ProjectCount != 1 {
		t.Fatalf("项目字节统计不正确: %+v", sn.Projects)
	}
	if sn.Projects.DocumentBytes != 30 {
		t.Fatalf("Y.Doc 数据库展示字节应为 30，实际 %d", sn.Projects.DocumentBytes)
	}
	if sn.Temp.UploadsBytes != 111 || sn.Temp.UploadsCount != 1 ||
		sn.Temp.ArtifactsBytes != 333+444 || sn.Temp.ArtifactsCount != 2 {
		t.Fatalf("临时区统计不正确: %+v", sn.Temp)
	}
	if sn.UsedBytes != 600+1300 || sn.RemainingBytes != (10<<20)-(600+1300) || sn.OverBytes != 0 {
		t.Fatalf("总量/剩余不正确: used=%d remain=%d over=%d", sn.UsedBytes, sn.RemainingBytes, sn.OverBytes)
	}
	if sn.FileCount != 3 {
		t.Fatalf("顶层 file_count 应为长期活跃数 3，实际 %d", sn.FileCount)
	}

	// 单项目/应用统计与 owner 口径一致（管理台复用）。
	pb, err := ProjectBytesTx(gdb, pid)
	if err != nil {
		t.Fatalf("ProjectBytesTx 失败: %v", err)
	}
	if pb.BillableBytes != 1300 || pb.UsedBytes != 2200 || pb.BlobCount != 4 {
		t.Fatalf("ProjectBytesTx 不正确: %+v", pb)
	}
	ab, err := AppBytes(ctx, 0)
	if err != nil || ab.BillableBytes != 1300 {
		t.Fatalf("AppBytes 不正确: %+v err=%v", ab, err)
	}
}

// TestSnapshotPendingUploadCountedAndAdmission 守待绑定上传账本：
//   - 未绑定 blob 的 pending 计入 used_bytes 与预检；
//   - 同 blob 与 live billable ref 去重，不重复计；
//   - 准入按 owner advisory 串行，重复预留导致超配额被拒绝。
func TestSnapshotPendingUploadCountedAndAdmission(t *testing.T) {
	gdb := withStorageUsageDB(t)
	withQuotaConfig(t, 1, 30) // 1MB
	uid := seedUsageUser(t, gdb)
	ctx := context.Background()
	now := time.Now().UTC()

	const pid = "PRJPENDING"
	if err := gdb.Create(&model.CanvasProject{ID: pid, Name: "待绑定项目", Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.ProjectMember{ProjectID: pid, UserID: uid, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	const pendingBlob = "p"
	shaPending := shaOf(pendingBlob)
	addBlob(t, gdb, shaPending, 300<<10)
	if err := gdb.Create(&model.ProjectUploadPending{
		ID: "PENDING1", ProjectID: pid, BlobID: shaPending, SizeBytes: 300 << 10, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	sn, err := Snapshot(ctx, uid)
	if err != nil {
		t.Fatalf("Snapshot 失败: %v", err)
	}
	if sn.Projects.PendingBytes != 300<<10 || sn.UsedBytes != 300<<10 || sn.Projects.BillableBytes != 0 {
		t.Fatalf("待绑定占用应计入 used/pending: %+v", sn)
	}
	var qe *QuotaError
	err = PreflightProjectUpload(ctx, uid, 800<<10)
	if !errors.As(err, &qe) || qe.Used != 300<<10 || qe.Need != 800<<10 {
		t.Fatalf("预检应包含 pending 并拒绝超额: %+v err=%v", qe, err)
	}

	// 已进入 live billable ref 的同一 blob 不重复计入。
	if err := gdb.Create(&model.WorkspacePath{
		ProjectID: pid, Path: "assets/a.png", Kind: "file", BlobID: shaPending, Version: 1, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	sn, err = Snapshot(ctx, uid)
	if err != nil {
		t.Fatalf("Snapshot 失败: %v", err)
	}
	if sn.Projects.PendingBytes != 0 || sn.Projects.BillableBytes != 300<<10 || sn.UsedBytes != 300<<10 {
		t.Fatalf("pending 与 live billable 应去重: %+v", sn)
	}
	if err := gdb.Where("id = ?", "PENDING1").Delete(&model.ProjectUploadPending{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Where("project_id = ?", pid).Delete(&model.WorkspacePath{}).Error; err != nil {
		t.Fatal(err)
	}

	// 准入事务：首笔 600KB 预留成功，第二笔 600KB 因 pending 占用被拒。
	var firstID string
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		id, aerr := AdmitProjectUploadTx(tx, uid, pid, 600<<10)
		firstID = id
		return aerr
	}); err != nil || firstID == "" {
		t.Fatalf("首笔准入失败: id=%q err=%v", firstID, err)
	}
	err = gdb.Transaction(func(tx *gorm.DB) error {
		_, aerr := AdmitProjectUploadTx(tx, uid, pid, 600<<10)
		return aerr
	})
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("并发/重复预留应超配额被拒，实际 %v", err)
	}
	// 释放预留后重新准入成功。
	if err := ReleaseUploadPending(ctx, gdb, firstID); err != nil {
		t.Fatalf("释放预留失败: %v", err)
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		_, aerr := AdmitProjectUploadTx(tx, uid, pid, 600<<10)
		return aerr
	}); err != nil {
		t.Fatalf("释放后应可准入: %v", err)
	}
}

func TestSnapshotDisabledAndOverStates(t *testing.T) {
	gdb := withStorageUsageDB(t)
	uid := seedUsageUser(t, gdb)
	now := time.Now().UTC()
	ctx := context.Background()

	withQuotaConfig(t, 0, 0)
	if err := gdb.Create(&model.LongTermFile{ID: "LT1", UserID: uid, SizeBytes: 10, Origin: model.LongTermOriginOpenAPI, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	sn, err := Snapshot(ctx, uid)
	if err != nil {
		t.Fatalf("Snapshot 失败: %v", err)
	}
	if sn.Enabled || sn.State != StateDisabled || sn.RemainingBytes != 0 || sn.OverBytes != 0 {
		t.Fatalf("未开通状态不正确: %+v", sn)
	}
	if sn.UsedBytes != 10 {
		t.Fatalf("disabled 仍应展示存量用量: %+v", sn)
	}

	// 降级为 1MB 配额并写入 2MB 长期文件 → over。
	withQuotaConfig(t, 1, 30)
	if err := gdb.Create(&model.LongTermFile{ID: "LT2", UserID: uid, SizeBytes: 2 << 20, Origin: model.LongTermOriginOpenAPI, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	sn, err = Snapshot(ctx, uid)
	if err != nil {
		t.Fatalf("Snapshot 失败: %v", err)
	}
	if sn.State != StateOver || sn.OverBytes <= 0 || sn.RemainingBytes != 0 {
		t.Fatalf("超额状态不正确: %+v", sn)
	}
}

func TestQuotaChecksAndMessages(t *testing.T) {
	gdb := withStorageUsageDB(t)
	uid := seedUsageUser(t, gdb)
	now := time.Now().UTC()
	ctx := context.Background()

	// 未开通：所有需新增云端存储的动作返回 ErrStorageDisabled。
	withQuotaConfig(t, 0, 0)
	if err := PreflightProjectUpload(ctx, uid, 10); !errors.Is(err, ErrStorageDisabled) {
		t.Fatalf("未开通预检应返回 ErrStorageDisabled，实际 %v", err)
	}
	if err := CheckCanStartStorageTask(ctx, uid); !errors.Is(err, ErrStorageDisabled) {
		t.Fatalf("未开通任务预检应返回 ErrStorageDisabled，实际 %v", err)
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		_, err := EnsureLongTermUploadTx(tx, uid, 10)
		return err
	}); !errors.Is(err, ErrStorageDisabled) {
		t.Fatalf("未开通长期上传应返回 ErrStorageDisabled，实际 %v", err)
	}
	if _, err := EnsureLongTermUploadTx(gdb, 999999999, 10); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("用户不存在应返回 ErrRecordNotFound，实际 %v", err)
	}

	// 1MB 配额：写满后预检/任务/写后校验均拒绝，并给出含数值的动态文案。
	withQuotaConfig(t, 1, 30)
	if err := gdb.Create(&model.LongTermFile{
		ID: "LT1", UserID: uid, SizeBytes: 1 << 20, Origin: model.LongTermOriginOpenAPI,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}
	err := CheckCanStartStorageTask(ctx, uid)
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("满额任务预检应返回 ErrQuotaExceeded，实际 %v", err)
	}
	msg := FormatQuotaMessage(err, 0)
	if !strings.Contains(msg, "已用 1 MB / 1 MB") {
		t.Fatalf("满额文案应含用量/配额，实际 %q", msg)
	}
	if err := PreflightProjectUpload(ctx, uid, 100); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("满额预检应返回 ErrQuotaExceeded，实际 %v", err)
	}
	var qe *QuotaError
	perr := PreflightProjectUpload(ctx, uid, 100)
	if !errors.As(perr, &qe) || qe.Need != 100 || qe.Quota != 1<<20 {
		t.Fatalf("QuotaError 数值不正确: %+v", qe)
	}
	if msg := FormatQuotaMessage(perr, 0); !strings.Contains(msg, "本次需要") {
		t.Fatalf("预检文案应含本次需要，实际 %q", msg)
	}

	// 未满但本次超出 → EnsureLongTermUploadTx 拒绝并带 Need/Over。
	if err := gdb.Model(&model.LongTermFile{}).Where("id = ?", "LT1").Update("size_bytes", 700<<10).Error; err != nil {
		t.Fatal(err)
	}
	err = gdb.Transaction(func(tx *gorm.DB) error {
		_, err := EnsureLongTermUploadTx(tx, uid, 400<<10)
		return err
	})
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("本次超出应被拒绝，实际 %v", err)
	}
	if !errors.As(err, &qe) || qe.Used != 700<<10 || qe.Need != 400<<10 {
		t.Fatalf("长期上传 QuotaError 数值不正确: %+v", qe)
	}
	policy, err := EnsureLongTermUploadTx(gdb, uid, 100<<10)
	if err != nil || policy.RetentionDays != 30 || policy.StorageMB != 1 {
		t.Fatalf("额度内应通过并返回策略: %+v err=%v", policy, err)
	}

	// 写后校验：项目新增可计费 blob 后超额 → ErrQuotaExceeded；删除后恢复。
	const pid = "PRJQUOTA"
	if err := gdb.Create(&model.CanvasProject{ID: pid, Name: "配额项目", Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.ProjectMember{ProjectID: pid, UserID: uid, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	sha := shaOf("9")
	addBlob(t, gdb, sha, 600<<10)
	if err := gdb.Create(&model.WorkspacePath{ProjectID: pid, Path: "assets/a.bin", Kind: "file", BlobID: sha, Version: 1, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	// 长期 700KB + 项目 600KB = 1.3MB > 1MB。
	if err := EnsureWithinQuotaTx(gdb, uid); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("写后校验应返回 ErrQuotaExceeded，实际 %v", err)
	}
	msg = FormatQuotaMessage(EnsureWithinQuotaTx(gdb, uid), 0)
	if !strings.Contains(msg, "已超出套餐容量") {
		t.Fatalf("超额文案应含超出容量，实际 %q", msg)
	}
	if err := gdb.Where("project_id = ? AND path = ?", pid, "assets/a.bin").Delete(&model.WorkspacePath{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := EnsureWithinQuotaTx(gdb, uid); err != nil {
		t.Fatalf("清理后写后校验应通过: %v", err)
	}
}

func TestEnqueueUsageChangedDedupAndPayload(t *testing.T) {
	gdb := withStorageUsageDB(t)
	uid := uint64(12345)

	for i := 0; i < 2; i++ {
		if err := gdb.Transaction(func(tx *gorm.DB) error {
			return EnqueueUsageChanged(tx, uid)
		}); err != nil {
			t.Fatalf("入队失败: %v", err)
		}
	}
	var rows []model.TaskOutbox
	if err := gdb.Where("event_type = ?", "storage.usage.changed").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("未处理同用户事件应去重为 1 条，实际 %d", len(rows))
	}
	if rows[0].ProjectID != "" {
		t.Fatalf("存储用量事件 project_id 应为空（避免被项目孤儿清理误删），实际 %q", rows[0].ProjectID)
	}
	var payload map[string]any
	if err := json.Unmarshal(rows[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["userId"] != "12345" {
		t.Fatalf("payload.userId 必须是字符串，实际 %#v", payload["userId"])
	}

	now := time.Now()
	if err := gdb.Model(&model.TaskOutbox{}).Where("id = ?", rows[0].ID).Update("processed_at", now).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		return EnqueueUsageChanged(tx, uid)
	}); err != nil {
		t.Fatal(err)
	}
	var count int64
	gdb.Model(&model.TaskOutbox{}).Where("event_type = ?", "storage.usage.changed").Count(&count)
	if count != 2 {
		t.Fatalf("处理完成后应可再次入队，实际 %d", count)
	}
}

func TestFormatQuotaMessageDisabled(t *testing.T) {
	if got := FormatQuotaMessage(ErrStorageDisabled, 0); got != "当前套餐未开通云端存储" {
		t.Fatalf("未开通文案不正确: %q", got)
	}
	if got := FormatQuotaMessage(errors.New("other"), 0); !strings.Contains(got, "云端存储空间不足") {
		t.Fatalf("兜底文案不正确: %q", got)
	}
}
