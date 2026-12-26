package canvasapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"testing"
	"time"

	dm "lingdong-api/apps/default/model"
	worksvc "lingdong-api/apps/default/service"
	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/model"
)

func seedPackageBlob(t *testing.T, ctx context.Context, uid uint64, data []byte) string {
	t.Helper()
	blob, err := blobService().Put(ctx, uid, bytes.NewReader(data), int64(len(data)), "application/octet-stream", "test")
	if err != nil {
		t.Fatalf("写测试 blob 失败: %v", err)
	}
	return blob.Sha256
}

func readZipEntries(t *testing.T, path string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("打开 zip 失败: %v", err)
	}
	defer zr.Close()
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("打开条目失败: %v", err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = raw
	}
	return out
}

// TestPackageWorkspaceZipCanonicalV2 断言服务端打包产物为 v2 规范：canvas/ 前缀、清单先行、媒体 STORE、剔除私有与根垃圾路径。
func TestPackageWorkspaceZipCanonicalV2(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	project, err := insertProjectWithOwner(uid, appID, "v2 打包测试", map[string]any{"aspectRatio": "16:9"})
	if err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	canvasJSON := []byte(`{"lingdongCanvas":true,"nodes":[],"edges":[]}`)
	batch := make([]blobs.BatchPathWrite, 0, 5)
	for _, item := range []struct {
		path string
		data []byte
	}{
		{"画布1.json", canvasJSON},
		{"assets/n1/pic.png", []byte("png-bytes")},
		{"assets/n1/doc.json", []byte(`{"a":1}`)},
		{".agent/session.json", []byte(`{"secret":true}`)},
		{"thumbs/cover.png", []byte("thumb")},
	} {
		batch = append(batch, blobs.BatchPathWrite{Path: item.path, Kind: "file", BlobID: seedPackageBlob(t, ctx, uid, item.data)})
	}
	if err := blobService().PutPathsBatch(ctx, project.ID, batch, uid); err != nil {
		t.Fatalf("批量写路径失败: %v", err)
	}
	pkg, err := packageWorkspaceZip(ctx, project.ID, nil)
	if err != nil {
		t.Fatalf("打包失败: %v", err)
	}
	defer pkg.cleanup()
	if pkg.projectName != "v2 打包测试" || pkg.fileCount != 3 {
		t.Fatalf("打包元信息不符: name=%q files=%d", pkg.projectName, pkg.fileCount)
	}
	entries := readZipEntries(t, pkg.path)
	if _, ok := entries["works-package.json"]; !ok {
		t.Fatal("缺少 works-package.json 清单")
	}
	if _, ok := entries["project.json"]; !ok {
		t.Fatal("缺少 project.json")
	}
	if _, ok := entries["canvas/画布1.json"]; !ok {
		t.Fatalf("画布未按 canvas/ 前缀打包: %v", keysOf(entries))
	}
	if _, ok := entries["canvas/assets/n1/pic.png"]; !ok {
		t.Fatal("素材未按 canvas/ 前缀打包")
	}
	for _, forbidden := range []string{"画布1.json", "canvas/.agent/session.json", "canvas/thumbs/cover.png", ".agent/session.json"} {
		if _, ok := entries[forbidden]; ok {
			t.Fatalf("不应打包私有/平铺路径: %s", forbidden)
		}
	}
	var manifest workPackageManifest
	if err := json.Unmarshal(entries["works-package.json"], &manifest); err != nil {
		t.Fatalf("清单不是合法 JSON: %v", err)
	}
	if manifest.FormatVersion != 2 || manifest.FileCount != 3 {
		t.Fatalf("清单头不符: %+v", manifest)
	}
	methods := map[string]string{}
	for _, f := range manifest.Files {
		methods[f.Path] = f.Method
	}
	if methods["canvas/assets/n1/pic.png"] != "store" || methods["canvas/画布1.json"] != "deflate" {
		t.Fatalf("压缩策略不符合规范: %v", methods)
	}
	// 同内容重复打包摘要稳定（固定条目时间/排序）
	pkg2, err := packageWorkspaceZip(ctx, project.ID, nil)
	if err != nil {
		t.Fatalf("二次打包失败: %v", err)
	}
	defer pkg2.cleanup()
	if pkg2.sha256 != pkg.sha256 {
		t.Fatalf("同内容打包摘要应稳定: %s != %s", pkg.sha256, pkg2.sha256)
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestImportV2AndLegacyDesktopPackages 断言服务端导入同时兼容 v2 包与旧桌面包（canvas/ 前缀）。
func TestImportV2AndLegacyDesktopPackages(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()

	v2Zip := worksImportZip(t, map[string]string{
		"works-package.json":     `{"formatVersion":2,"fileCount":2,"totalBytes":9,"files":[{"path":"canvas/画布1.json","size":2,"method":"deflate"},{"path":"canvas/assets/n1/a.txt","size":7,"method":"deflate"}]}`,
		"project.json":           `{"name":"v2 导入","mode":"canvas","schema_version":1,"settings":{"aspectRatio":"9:16"}}`,
		"canvas/画布1.json":        `{}`,
		"canvas/assets/n1/a.txt": "hello!!",
	})
	seedImportWork(t, gdb, appID, uid, "01WORKIMPORTV2000000000001", v2Zip)
	pid, err := importWorkPackage(ctx, uid, "01WORKIMPORTV2000000000001")
	if err != nil {
		t.Fatalf("导入 v2 包失败: %v", err)
	}
	var rows []model.WorkspacePath
	if err := gdb.Where("project_id = ?", pid).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, r := range rows {
		paths[r.Path] = true
	}
	if !paths["画布1.json"] || !paths["assets/n1/a.txt"] {
		t.Fatalf("v2 导入应剥离 canvas/ 前缀写入工作区: %v", paths)
	}
	if paths["canvas/画布1.json"] || paths["works-package.json"] {
		t.Fatalf("清单/前缀路径不应写入工作区: %v", paths)
	}

	// 旧桌面包：canvas/ 前缀 + 根私有目录，应归一化为平铺工作区并丢弃私有目录
	desktopZip := worksImportZip(t, map[string]string{
		"project.json":           `{"name":"旧桌面","mode":"canvas","schema_version":1}`,
		"canvas/画布1.json":        `{"lingdongCanvas":true,"nodes":[]}`,
		"canvas/assets/n1/a.txt": "legacy",
		"thumbs/x.png":           "thumb",
		"llm-chat/session.json":  `{"secret":true}`,
	})
	seedImportWork(t, gdb, appID, uid, "01WORKIMPORTLEGACYDESKTOP1", desktopZip)
	pid2, err := importWorkPackage(ctx, uid, "01WORKIMPORTLEGACYDESKTOP1")
	if err != nil {
		t.Fatalf("导入旧桌面包失败: %v", err)
	}
	var legacyRows []model.WorkspacePath
	if err := gdb.Where("project_id = ?", pid2).Find(&legacyRows).Error; err != nil {
		t.Fatal(err)
	}
	legacyPaths := map[string]bool{}
	for _, r := range legacyRows {
		legacyPaths[r.Path] = true
	}
	if !legacyPaths["assets/n1/a.txt"] {
		t.Fatalf("旧桌面包应剥离 canvas/ 前缀: %v", legacyPaths)
	}
	// 合法画布文档进初始 Y.Doc，不占工作区路径。
	if legacyPaths["画布1.json"] {
		t.Fatalf("旧桌面包的画布文档不应写入工作区路径: %v", legacyPaths)
	}
	legacyRecords, err := loadProjectCanvasRecords(ctx, pid2)
	if err != nil || len(legacyRecords) != 1 || legacyRecords[0].ID != "画布1.json" {
		t.Fatalf("旧桌面包画布应进入初始 Y.Doc: records=%+v err=%v", legacyRecords, err)
	}
	if legacyPaths["canvas/画布1.json"] || legacyPaths["thumbs/x.png"] || legacyPaths["llm-chat/session.json"] {
		t.Fatalf("旧桌面包私有/前缀路径不应写入: %v", legacyPaths)
	}
}

// TestImportCanvasDocBecomesYDoc 断言导入包中的画布 JSON 与节点正文编码进项目初始 Y.Doc（不再写工作区），
// 且再次打包时由 Y.Doc 物化出同一份画布文档与正文（即使工作区残留过期文件也以 Y.Doc 为准）。
func TestImportCanvasDocBecomesYDoc(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	const workID = "01WORKIMPORTDOC0000000001"
	seedImportWork(t, gdb, appID, uid, workID, worksImportZip(t, map[string]string{
		"project.json":                `{"name":"文档往返","mode":"canvas","schema_version":1,"settings":{"aspectRatio":"16:9"}}`,
		"canvas/画布1.json":             `{"lingdongCanvas":true,"nodes":[{"id":"n1","type":"textNode","position":{"x":10,"y":20},"width":300,"height":200,"data":{"label":"节点一","textPath":"assets/n1/content.md","foo":"bar"}}],"edges":[],"viewport":{"x":5,"y":6,"zoom":1.5}}`,
		"canvas/assets/n1/content.md": "正文内容",
		"canvas/assets/n1/pic.png":    "png-bytes",
	}))
	pid, err := importWorkPackage(ctx, uid, workID)
	if err != nil {
		t.Fatalf("导入失败: %v", err)
	}
	records, err := loadProjectCanvasRecords(ctx, pid)
	if err != nil {
		t.Fatalf("读取 Y.Doc 失败: %v", err)
	}
	if len(records) != 1 || records[0].ID != "画布1.json" || len(records[0].Nodes) != 1 {
		t.Fatalf("Y.Doc 画布/节点不符: %+v", records)
	}
	node := records[0].Nodes[0]
	if node.ID != "n1" || node.Text == nil || *node.Text != "正文内容" || node.Label == nil || *node.Label != "节点一" {
		t.Fatalf("Y.Doc 节点/正文不符: %+v", node)
	}
	if records[0].Viewport.Zoom != 1.5 {
		t.Fatalf("Y.Doc 视口不符: %+v", records[0].Viewport)
	}

	var rows []model.WorkspacePath
	if err := gdb.Where("project_id = ?", pid).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	workspacePaths := map[string]bool{}
	for _, r := range rows {
		workspacePaths[r.Path] = true
	}
	if workspacePaths["画布1.json"] || workspacePaths["assets/n1/content.md"] {
		t.Fatalf("画布 JSON 与节点正文不应写入工作区路径: %v", workspacePaths)
	}
	if !workspacePaths["assets/n1/pic.png"] {
		t.Fatalf("素材应写入工作区路径: %v", workspacePaths)
	}

	// 写入过期的工作区画布/正文，打包应仍以 Y.Doc 物化结果为准。
	stale := []blobs.BatchPathWrite{
		{Path: "画布1.json", Kind: "file", BlobID: seedPackageBlob(t, ctx, uid, []byte(`{"lingdongCanvas":true,"nodes":[],"edges":[]}`))},
		{Path: "assets/n1/content.md", Kind: "file", BlobID: seedPackageBlob(t, ctx, uid, []byte("过期正文"))},
	}
	if err := blobService().PutPathsBatch(ctx, pid, stale, uid); err != nil {
		t.Fatalf("写入过期工作区文件失败: %v", err)
	}
	pkg, err := packageWorkspaceZip(ctx, pid, nil)
	if err != nil {
		t.Fatalf("打包失败: %v", err)
	}
	defer pkg.cleanup()
	entries := readZipEntries(t, pkg.path)
	if got := string(entries["canvas/assets/n1/content.md"]); got != "正文内容" {
		t.Fatalf("正文应以 Y.Doc 为准: %q", got)
	}
	var doc workCanvasV1Document
	if err := json.Unmarshal(entries["canvas/画布1.json"], &doc); err != nil {
		t.Fatalf("物化画布 JSON 非法: %v", err)
	}
	if !doc.LingdongCanvas || len(doc.Nodes) != 1 || doc.Nodes[0].ID != "n1" || doc.Nodes[0].Data["textPath"] != "assets/n1/content.md" {
		t.Fatalf("物化画布节点不符: %+v", doc)
	}
	if doc.Nodes[0].Data["foo"] != "bar" || doc.Nodes[0].Data["label"] != "节点一" {
		t.Fatalf("物化节点业务字段丢失: %+v", doc.Nodes[0].Data)
	}
	if got := string(entries["canvas/assets/n1/pic.png"]); got != "png-bytes" {
		t.Fatalf("素材打包内容不符: %q", got)
	}
}

// TestReimportRepairsLegacyWorkspaceOnlyProject 断言旧版导入（仅写工作区画布 JSON、协作文档为空）的项目
// 再次拉取时会把工作区画布补写进 Y.Doc；已有协作文档的项目重新拉取保持幂等且不重复写文档。
func TestReimportRepairsLegacyWorkspaceOnlyProject(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	project, err := insertProjectWithOwner(uid, appID, "旧导入项目", map[string]any{"aspectRatio": "9:16"})
	if err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	canvasJSON := []byte(`{"lingdongCanvas":true,"nodes":[{"id":"n1","type":"remote-textNode","data":{"label":"旧节点","textPath":"assets/n1/content.md"}}],"edges":[]}`)
	batch := []blobs.BatchPathWrite{
		{Path: "画布1.json", Kind: "file", BlobID: seedPackageBlob(t, ctx, uid, canvasJSON)},
		{Path: "assets/n1/content.md", Kind: "file", BlobID: seedPackageBlob(t, ctx, uid, []byte("旧正文"))},
	}
	if err := blobService().PutPathsBatch(ctx, project.ID, batch, uid); err != nil {
		t.Fatalf("写旧项目工作区失败: %v", err)
	}
	const workID = "01WORKIMPORTLEGACYREPAIR01"
	seedImportWork(t, gdb, appID, uid, workID, worksImportZip(t, map[string]string{
		"project.json":    `{"name":"旧导入项目","mode":"canvas","schema_version":1}`,
		"canvas/画布1.json": `{"lingdongCanvas":true,"nodes":[],"edges":[]}`,
	}))
	if err := gdb.Create(&model.CanvasWorkImport{AppID: appID, UserID: uid, WorkID: workID, ProjectID: project.ID, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	if records, err := loadProjectCanvasRecords(ctx, project.ID); err != nil || len(records) != 0 {
		t.Fatalf("修复前协作文档应为空: records=%+v err=%v", records, err)
	}
	pid, err := importWorkPackage(ctx, uid, workID)
	if err != nil || pid != project.ID {
		t.Fatalf("重新拉取应返回既有项目并补齐画布: pid=%q err=%v", pid, err)
	}
	records, err := loadProjectCanvasRecords(ctx, project.ID)
	if err != nil || len(records) != 1 || len(records[0].Nodes) != 1 {
		t.Fatalf("旧项目画布应补写进 Y.Doc: records=%+v err=%v", records, err)
	}
	node := records[0].Nodes[0]
	if node.ID != "n1" || node.Text == nil || *node.Text != "旧正文" {
		t.Fatalf("旧工作区节点正文应写入 Y.Doc: %+v", node)
	}
	// 再次拉取：已有画布，不追加新文档版本/增量。
	var snapsBefore, updatesBefore int64
	gdb.Model(&model.DocSnapshot{}).Where("project_id = ?", project.ID).Count(&snapsBefore)
	gdb.Model(&model.DocUpdate{}).Where("project_id = ?", project.ID).Count(&updatesBefore)
	if _, err := importWorkPackage(ctx, uid, workID); err != nil {
		t.Fatalf("再次拉取失败: %v", err)
	}
	var snapsAfter, updatesAfter int64
	gdb.Model(&model.DocSnapshot{}).Where("project_id = ?", project.ID).Count(&snapsAfter)
	gdb.Model(&model.DocUpdate{}).Where("project_id = ?", project.ID).Count(&updatesAfter)
	if snapsAfter != snapsBefore || updatesAfter != updatesBefore {
		t.Fatalf("已有画布时不应重复写文档: snaps %d→%d updates %d→%d", snapsBefore, snapsAfter, updatesBefore, updatesAfter)
	}
}

// TestExistingWorkImportRepairsLegacyPrefixedProject 断言命中旧坏项目映射时删除映射重导且不重复计数。
func TestExistingWorkImportRepairsLegacyPrefixedProject(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	oldProject, err := insertProjectWithOwner(uid, appID, "旧坏项目", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	badPath := `canvas/画布1.json`
	if err := blobService().PutPathsBatch(ctx, oldProject.ID, []blobs.BatchPathWrite{{Path: badPath, Kind: "file"}}, uid); err != nil {
		t.Fatalf("写坏项目路径失败: %v", err)
	}
	const workID = "01WORKIMPORTREPAIR00000001"
	if err := gdb.Create(&model.CanvasWorkImport{AppID: appID, UserID: uid, WorkID: workID, ProjectID: oldProject.ID, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	existing, repaired, err := existingWorkImportProject(ctx, appID, uid, workID)
	if err != nil || existing != "" || !repaired {
		t.Fatalf("旧坏项目应触发重导: existing=%q repaired=%v err=%v", existing, repaired, err)
	}
	var mappingCount int64
	gdb.Model(&model.CanvasWorkImport{}).Where("work_id = ?", workID).Count(&mappingCount)
	if mappingCount != 0 {
		t.Fatalf("旧坏项目映射应被删除，实际 %d", mappingCount)
	}
	// 重新放回旧映射，验证正式导入链路命中修复分支时不累计 clone_count
	if err := gdb.Create(&model.CanvasWorkImport{AppID: appID, UserID: uid, WorkID: workID, ProjectID: oldProject.ID, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}

	seedImportWork(t, gdb, appID, uid, workID, worksImportZip(t, map[string]string{
		"project.json":    `{"name":"修复后项目","mode":"canvas","schema_version":1}`,
		"canvas/画布1.json": `{"lingdongCanvas":true,"nodes":[]}`,
	}))
	newID, err := importWorkPackage(ctx, uid, workID)
	if err != nil || newID == "" || newID == oldProject.ID {
		t.Fatalf("应重新导入为新项目: new=%q old=%q err=%v", newID, oldProject.ID, err)
	}
	var work dm.Work
	if err := gdb.Where("id = ?", workID).First(&work).Error; err != nil {
		t.Fatal(err)
	}
	if work.CloneCount != 0 {
		t.Fatalf("修复旧映射重导不应累加 clone_count，实际 %d", work.CloneCount)
	}
}

// TestUploadSessionFlow 断言分片上传会话：创建/写片/查询/完成/清理，以及作品删除清理会话。
func TestUploadSessionFlow(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	work, err := worksvc.CreateDraft(ctx, gdb, appID, uid, worksvc.CreateDraftInput{
		Title: "分片测试", CategoryID: "other", LicenseVersion: "2026-12-11", Agreed: true,
		ProjectName: "分片项目", SchemaVersion: 1, ProjectSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("建草稿失败: %v", err)
	}
	payload := append([]byte("PK\x03\x04"), bytes.Repeat([]byte("a"), 1024)...)
	view, err := worksvc.CreateUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, worksvc.CreateUploadSessionInput{
		Size: int64(len(payload)), SHA256: sha256Hex(payload), Ext: "zip", Filename: "project.zip",
	})
	if err != nil {
		t.Fatalf("创建上传会话失败: %v", err)
	}
	if _, err := worksvc.PutUploadChunk(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID, 0, bytes.NewReader(payload)); err != nil {
		t.Fatalf("写分片失败: %v", err)
	}
	state, err := worksvc.GetUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID)
	if err != nil || len(state.Uploaded) != 1 || state.Uploaded[0] != 0 {
		t.Fatalf("查询会话已上传分片不符: %+v err=%v", state, err)
	}
	asset, err := worksvc.CompleteUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID)
	if err != nil {
		t.Fatalf("完成上传失败: %v", err)
	}
	if asset.SHA256 != sha256Hex(payload) {
		t.Fatalf("资产摘要不一致: %s", asset.SHA256)
	}
	var sessions, chunks int64
	gdb.Model(&dm.WorkUploadSession{}).Where("id = ?", view.SessionID).Count(&sessions)
	gdb.Model(&dm.WorkUploadChunk{}).Where("session_id = ?", view.SessionID).Count(&chunks)
	if sessions != 0 || chunks != 0 {
		t.Fatalf("完成后会话与分片应清理: sessions=%d chunks=%d", sessions, chunks)
	}

	// 新会话未完成时删除草稿，应清理会话与分片记录
	view2, err := worksvc.CreateUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, worksvc.CreateUploadSessionInput{
		Size: int64(len(payload)), SHA256: sha256Hex(payload), Ext: "zip", Filename: "project.zip",
	})
	if err != nil {
		t.Fatalf("创建第二会话失败: %v", err)
	}
	if _, err := worksvc.PutUploadChunk(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view2.SessionID, 0, bytes.NewReader(payload)); err != nil {
		t.Fatalf("写第二会话分片失败: %v", err)
	}
	if err := worksvc.DeleteMine(ctx, gdb, appID, uid, work.ID); err != nil {
		t.Fatalf("删除草稿失败: %v", err)
	}
	gdb.Model(&dm.WorkUploadSession{}).Where("id = ?", view2.SessionID).Count(&sessions)
	if sessions != 0 {
		t.Fatalf("删除草稿应清理上传会话，残留 %d", sessions)
	}
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// TestImportMoreThanBatchLimitPaths 断言合法项目超过单批 5000 条路径时仍可完整导入（按批写入，不丢文件）。
func TestImportMoreThanBatchLimitPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过大批量路径导入测试")
	}
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	files := map[string]string{
		"project.json": `{"name":"大批量导入","mode":"canvas","schema_version":1}`,
	}
	for i := 0; i < workImportBatchPathsMax+1; i++ {
		files[fmt.Sprintf("canvas/assets/n1/f%05d.txt", i)] = ""
	}
	const workID = "01WORKIMPORTBATCH0000001"
	seedImportWork(t, gdb, appID, uid, workID, worksImportZip(t, files))
	pid, err := importWorkPackage(ctx, uid, workID)
	if err != nil {
		t.Fatalf("超过单批上限的合法项目导入失败: %v", err)
	}
	var count int64
	if err := gdb.Model(&model.WorkspacePath{}).Where("project_id = ?", pid).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	// 5001 个包内文件 + 导入后物化的 project.json
	if want := int64(workImportBatchPathsMax + 2); count != want {
		t.Fatalf("应按批写完全部路径，期望 %d 实际 %d", want, count)
	}
}
