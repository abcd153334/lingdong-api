package canvasapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	defaultapp "lingdong-api/apps/default"
	dm "lingdong-api/apps/default/model"
	worksvc "lingdong-api/apps/default/service"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/storageusage"
)

const worksImportTestSchema = "ld_test_canvas_works_import"

func worksImportTestDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + worksImportTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+worksImportTestSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.App{}, &model.User{}, &model.LongTermFile{}, &model.Upload{}, &model.File{},
		&model.CanvasProject{}, &model.CanvasWorkImport{},
		&model.ProjectMember{}, &model.ProjectInvitation{}, &model.ProjectActivity{},
		&model.ProjectChatMessage{}, &model.ProjectChatRead{}, &model.UserNotification{},
		&model.DocUpdate{}, &model.DocSnapshot{}, &model.CollabRoom{},
		&model.CanvasTask{}, &model.CanvasTaskBatch{}, &model.NodeGenerationGuard{},
		&model.TaskOutbox{}, &model.Blob{}, &model.ProjectBlob{}, &model.ProjectUploadPending{}, &model.WorkspacePath{},
		&model.ProjectOutput{}, &model.CanvasTaskMessage{}, &model.CanvasTaskCall{},
		&model.CanvasRunEvent{}, &model.CanvasCall{},
		&model.CanvasMediaGroup{}, &model.CanvasMediaItem{}, &model.CanvasMediaPendingDelete{},
		&model.StoragePendingDelete{},
		&dm.Work{}, &dm.WorkAsset{}, &dm.WorkUploadSession{}, &dm.WorkUploadChunk{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		appsvc.ResetPublicCacheForTest()
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + worksImportTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func worksImportTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("STORAGE_DIR", t.TempDir())
	conf.Load()
	prev := conf.System().All()
	conf.System().Set("storage", json.RawMessage(`{"active":"none","channels":{"none":{}}}`))
	conf.System().Set("group_discount", json.RawMessage(`{"default":{"discount":1000000,"storage_mb":2048,"retention_days":30}}`))
	t.Cleanup(func() {
		conf.System().Reload(prev)
		appsvc.ResetPublicCacheForTest()
	})
}

func worksImportZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("写 zip 条目失败: %v", err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatalf("写 zip 内容失败: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 zip 失败: %v", err)
	}
	return buf.Bytes()
}

func seedImportWork(t *testing.T, gdb *gorm.DB, appID, uid uint64, workID string, zipBody []byte) dm.Work {
	t.Helper()
	ctx := context.Background()
	sum := sha256.Sum256(zipBody)
	sha := hex.EncodeToString(sum[:])
	ref, err := storage.PutActive(ctx, "works/"+workID+"/project.zip", bytes.NewReader(zipBody), int64(len(zipBody)), "application/zip")
	if err != nil {
		t.Fatalf("写作品包对象失败: %v", err)
	}
	now := time.Now()
	work := dm.Work{
		ID: workID, AppID: appID, UserID: uid, Title: "分享作品", CategoryID: "other",
		Status: dm.WorkStatusApproved, LicenseVersion: "v1", ProjectName: "磁盘里的项目名",
		SchemaVersion: 1, ProjectSHA256: sha, CloneCount: 0, CreatedAt: now, UpdatedAt: now,
	}
	if err := gdb.Create(&work).Error; err != nil {
		t.Fatalf("建作品失败: %v", err)
	}
	asset := dm.WorkAsset{
		ID: "A" + workID[1:], WorkID: workID, Kind: dm.WorkAssetProject,
		StorageBackend: ref.Backend, StorageBucket: ref.Bucket, StorageKey: ref.Key,
		Filename: "project.zip", SizeBytes: int64(len(zipBody)), ContentType: "application/zip",
		SHA256: sha, CreatedAt: now,
	}
	if err := gdb.Create(&asset).Error; err != nil {
		t.Fatalf("建作品项目包资产失败: %v", err)
	}
	return work
}

func seedImportBase(t *testing.T, gdb *gorm.DB) (appID, uid uint64) {
	t.Helper()
	app := model.App{Slug: defaultapp.New().Slug(), Name: defaultapp.New().Name(), Status: 1}
	if err := gdb.Create(&app).Error; err != nil {
		t.Fatalf("建默认应用失败: %v", err)
	}
	appsvc.ResetPublicCacheForTest()
	user := model.User{Username: "wi" + hex.EncodeToString([]byte(time.Now().Format("150405.000000")))[:8], PasswordHash: "x", Group: "default", AffCode: "wiaff"}
	if err := gdb.Create(&user).Error; err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	return app.ID, user.ID
}

func TestImportWorkPackageAndDedupe(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)

	const workID = "01WORKIMPORTTEST000000001"
	zipBody := worksImportZip(t, map[string]string{
		"project.json":           `{"name":"导入项目","mode":"canvas","schema_version":1,"settings":{"aspectRatio":"9:16","canvas":{"video":{"modelEntryId":"m1"}}}}`,
		"画布1.json":               `{"nodes":[],"edges":[]}`,
		"assets/n1/a.txt":        "hello",
		"assets/empty.txt":       "",
		".agent/should-skip.txt": "secret",
	})
	seedImportWork(t, gdb, appID, uid, workID, zipBody)
	ctx := context.Background()

	pid, err := importWorkPackage(ctx, uid, workID)
	if err != nil {
		t.Fatalf("首次导入失败: %v", err)
	}
	var project projectRow
	if err := gdb.Where("id = ?", pid).First(&project).Error; err != nil {
		t.Fatalf("导入项目不存在: %v", err)
	}
	if project.Name != "导入项目" {
		t.Fatalf("项目名应保留包内 project.json：%q", project.Name)
	}
	settings := projectSettings(project.Settings)
	if settings["aspectRatio"] != "9:16" {
		t.Fatalf("项目设置应保留 aspectRatio=9:16：%#v", settings)
	}
	items, err := blobService().ListPaths(ctx, pid, "", 100)
	if err != nil {
		t.Fatalf("读取导入路径失败: %v", err)
	}
	paths := make(map[string]string, len(items))
	for _, item := range items {
		paths[item.Path] = item.BlobID
	}
	if paths["assets/n1/a.txt"] == "" {
		t.Fatalf("导入缺少工作区文件: %#v", paths)
	}
	// 画布文档不再写入工作区路径，而是作为项目初始 Y.Doc 快照（云端画布唯一真相）。
	if _, ok := paths["画布1.json"]; ok {
		t.Fatalf("画布文档不应写入工作区路径: %#v", paths)
	}
	records, err := loadProjectCanvasRecords(ctx, pid)
	if err != nil {
		t.Fatalf("读取导入项目画布文档失败: %v", err)
	}
	if len(records) != 1 || records[0].ID != "画布1.json" {
		t.Fatalf("导入包画布应编码进初始 Y.Doc: %+v", records)
	}
	if _, ok := paths[".agent/should-skip.txt"]; ok {
		t.Fatal("作品包排除目录不得导入")
	}
	if _, ok := paths["assets/empty.txt"]; !ok {
		t.Fatal("空文件也应以空 blob 路径导入")
	}
	_, rc, _, err := blobService().Open(ctx, paths["assets/n1/a.txt"])
	if err != nil {
		t.Fatalf("打开导入 blob 失败: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "hello" {
		t.Fatalf("导入 blob 内容不一致: %q", body)
	}

	again, err := importWorkPackage(ctx, uid, workID)
	if err != nil || again != pid {
		t.Fatalf("重复导入应返回既有项目 pid=%q err=%v", again, err)
	}
	var count int64
	gdb.Model(&projectRow{}).Count(&count)
	if count != 1 {
		t.Fatalf("重复导入不应新建项目，项目数=%d", count)
	}
	var work dm.Work
	if err := gdb.Where("id = ?", workID).First(&work).Error; err != nil {
		t.Fatal(err)
	}
	if work.CloneCount != 1 {
		t.Fatalf("首次新导入应累加 clone_count=1，实际 %d", work.CloneCount)
	}

	// 删除项目会清掉幂等映射，之后可重新建立映射。
	if _, err := removeProjectCascade(ctx, pid); err != nil {
		t.Fatalf("删除导入项目失败: %v", err)
	}
	var mappingCount int64
	gdb.Model(&model.CanvasWorkImport{}).Where("work_id = ?", workID).Count(&mappingCount)
	if mappingCount != 0 {
		t.Fatalf("项目删除后导入映射必须清理，实际残留 %d", mappingCount)
	}
	if existing, _, err := existingWorkImportProject(ctx, appID, uid, workID); err != nil || existing != "" {
		t.Fatalf("映射清理后应允许重新导入: pid=%q err=%v", existing, err)
	}
}

// TestImportWorkPackagePreflightUsesPlannedBytes 守：导入必须按真实待写入字节预检，
// 超限时在创建项目/写任何 blob 之前拒绝。
func TestImportWorkPackagePreflightUsesPlannedBytes(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	// 1MB 配额，zip 内未压缩条目 2MB 必须被预检拒绝（旧实现传 0 会跳过体积比较）。
	conf.System().Set("group_discount", json.RawMessage(`{"default":{"discount":1000000,"storage_mb":1,"retention_days":30}}`))
	const workID = "01WORKIMPORTTEST000000009"
	seedImportWork(t, gdb, appID, uid, workID, worksImportZip(t, map[string]string{
		"project.json":   `{"name":"超限项目","mode":"canvas","schema_version":1,"settings":{}}`,
		"assets/big.bin": strings.Repeat("x", 2<<20),
	}))
	_, err := importWorkPackage(context.Background(), uid, workID)
	if !errors.Is(err, storageusage.ErrQuotaExceeded) {
		t.Fatalf("超限导入应在写对象前被预检拒绝，实际 %v", err)
	}
	var projects, blobs int64
	gdb.Model(&projectRow{}).Count(&projects)
	gdb.Model(&model.Blob{}).Count(&blobs)
	if projects != 0 || blobs != 0 {
		t.Fatalf("预检拒绝不得创建项目或 blob，projects=%d blobs=%d", projects, blobs)
	}
}

func TestImportWorkPackageConcurrentDedupe(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	const workID = "01WORKIMPORTTEST000000002"
	seedImportWork(t, gdb, appID, uid, workID, worksImportZip(t, map[string]string{
		"project.json": `{"name":"并发项目","mode":"canvas","schema_version":1,"settings":{}}`,
		"画布1.json":     `{}`,
	}))

	ctx := context.Background()
	results := make([]string, 2)
	errsCh := make([]error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errsCh[idx] = importWorkPackage(ctx, uid, workID)
		}(i)
	}
	wg.Wait()
	for i := 0; i < 2; i++ {
		if errsCh[i] != nil {
			t.Fatalf("并发导入 %d 失败: %v", i, errsCh[i])
		}
	}
	if results[0] != results[1] || results[0] == "" {
		t.Fatalf("并发导入应返回同一项目: %#v", results)
	}
	var count int64
	gdb.Model(&projectRow{}).Count(&count)
	if count != 1 {
		t.Fatalf("并发导入只能创建一个项目，实际 %d", count)
	}
	var mapping int64
	gdb.Model(&model.CanvasWorkImport{}).Where("work_id = ?", workID).Count(&mapping)
	if mapping != 1 {
		t.Fatalf("并发导入只应有一条映射，实际 %d", mapping)
	}
}

func TestImportWorkPackageRejectsUnsafeOrMissingPackage(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()

	seedImportWork(t, gdb, appID, uid, "01WORKIMPORTTEST000000003", worksImportZip(t, map[string]string{
		"project.json": `{"name":"坏包","mode":"canvas","schema_version":1,"settings":{}}`,
		"../evil.txt":  "x",
	}))
	if _, err := importWorkPackage(ctx, uid, "01WORKIMPORTTEST000000003"); err == nil {
		t.Fatal("含穿越路径的项目包必须拒绝")
	} else {
		var def errs.Def
		if !errors.As(err, &def) || def.Code != errs.CodeInvalidParam {
			t.Fatalf("非法项目包应映射 invalid_param，实际 %v", err)
		}
	}

	seedImportWork(t, gdb, appID, uid, "01WORKIMPORTTEST000000004", worksImportZip(t, map[string]string{
		"画布1.json": `{}`,
	}))
	if _, err := importWorkPackage(ctx, uid, "01WORKIMPORTTEST000000004"); err == nil {
		t.Fatal("缺少 project.json 的项目包必须拒绝")
	}

	if _, err := importWorkPackage(ctx, uid, "01WORKIMPORTTEST999999999"); !errors.Is(err, worksvc.ErrWorkNotFound) {
		t.Fatalf("不存在的作品应返回 work_not_found，实际 %v", err)
	}
	var count int64
	gdb.Model(&projectRow{}).Count(&count)
	if count != 0 {
		t.Fatalf("失败导入不得留下项目行，实际 %d", count)
	}
}
