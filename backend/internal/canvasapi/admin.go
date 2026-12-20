package canvasapi

import (
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pagination"
	"lingdong-api/internal/pkg/response"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/audit"
)

// requireAdminApp 校验路径里的应用存在；不存在统一回 app_not_found。
//
// 云项目与本地模型都是「应用作用域」的管理端点，不校验时未知 app id 会返回
// 空列表/零统计，甚至允许为不存在的应用写入安装记录（孤儿数据）。
func requireAdminApp(c *gin.Context, appID uint64) bool {
	if _, err := appsvc.Get(c.Request.Context(), db.DB, appID); err != nil {
		if errors.Is(err, appsvc.ErrNotFound) {
			response.FailDef(c, errs.AppNotFound)
			return false
		}
		response.FailDef(c, errs.Internal)
		return false
	}
	return true
}

// 管理台「云项目」页签的接口：按应用作用域列出/查看/停用/删除用户创建的云端项目。
//
// 与用户侧的分工：用户侧按 `user_id` 过滤（本人），管理侧按 `app_id` 过滤（整个应用），
// 后者必须能跨用户看到项目与占用，否则「这个应用用了多少存储」无从回答。

type adminProjectView struct {
	ID           string `json:"id"`
	AppID        uint64 `json:"app_id"`
	UserID       uint64 `json:"user_id"`
	Username     string `json:"username"`
	Name         string `json:"name"`
	Status       int16  `json:"status"`
	Revision     int64  `json:"revision"`
	StorageBytes int64  `json:"storage_bytes"`
	UpdatedAt    string `json:"updated_at"`
	CreatedAt    string `json:"created_at"`
}

// adminListProjects GET /api/admin/apps/:id/projects
func adminListProjects(c *gin.Context) {
	appID, ok := parseUint(c.Param("id"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !requireAdminApp(c, appID) {
		return
	}
	p, err := pagination.Parse(c)
	if err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	query := db.DB.Model(&projectRow{}).Where("app_id = ?", appID)
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		query = query.Where("name ILIKE ?", "%"+q+"%")
	}
	if status := strings.TrimSpace(c.Query("status")); status != "" {
		n, ok := parseUint(status)
		if !ok || (int16(n) != model.CanvasProjectStatusEnabled && int16(n) != model.CanvasProjectStatusDisabled) {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		query = query.Where("status = ?", n)
	}
	if uid := strings.TrimSpace(c.Query("user_id")); uid != "" {
		n, ok := parseUint(uid)
		if !ok {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		query = query.Where("EXISTS (SELECT 1 FROM project_members pm WHERE pm.project_id = canvas_projects.id AND pm.role = ? AND pm.user_id = ?)",
			model.ProjectRoleOwner, n)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	var rows []projectRow
	if err := query.Order("updated_at DESC").Offset(p.Offset()).Limit(p.Limit()).Find(&rows).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	owners := ownerIDsOfProjects(rows)
	names := usernamesOfIDs(owners)
	sizes := storageBytesOf(rows)
	items := make([]adminProjectView, 0, len(rows))
	for i := range rows {
		ownerID := owners[rows[i].ID]
		items = append(items, toAdminView(&rows[i], ownerID, names[ownerID], sizes[rows[i].ID]))
	}
	response.OK(c, pagination.New(items, total, p))
}

// adminGetProject GET /api/admin/apps/:id/projects/:pid
func adminGetProject(c *gin.Context) {
	appID, ok := parseUint(c.Param("id"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !requireAdminApp(c, appID) {
		return
	}
	row, err := loadAdminProject(appID, c.Param("pid"))
	if err != nil {
		failErr(c, err)
		return
	}
	var fileCount int64
	_ = db.DB.Model(&model.WorkspacePath{}).Where("project_id = ?", row.ID).Count(&fileCount).Error
	ownerID, _ := acl.OwnerUserID(db.DB, row.ID)
	detail := gin.H{
		"project":    toAdminView(row, ownerID, usernameOf(ownerID), projectStorageBytes(row.ID)),
		"file_count": fileCount,
	}
	response.OK(c, detail)
}

// adminSetProjectStatus PATCH /api/admin/apps/:id/projects/:pid/status
//
// 停用不删数据：可恢复，且停用后用户侧打开/同步/生成统一被拒（`loadProject`）。
func adminSetProjectStatus(c *gin.Context) {
	appID, ok := parseUint(c.Param("id"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !requireAdminApp(c, appID) {
		return
	}
	row, err := loadAdminProject(appID, c.Param("pid"))
	if err != nil {
		failErr(c, err)
		return
	}
	var req struct {
		Status int16  `json:"status"`
		Reason string `json:"reason"`
	}
	if !jsonBody(c, &req) {
		return
	}
	if req.Status != model.CanvasProjectStatusEnabled && req.Status != model.CanvasProjectStatusDisabled {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if req.Status == model.CanvasProjectStatusDisabled && strings.TrimSpace(req.Reason) == "" {
		// 停用必须带原因：事后追责时「为什么停」比「谁停的」更难还原。
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if err := db.DB.Model(&projectRow{}).Where("id = ?", row.ID).
		Updates(map[string]any{"status": req.Status, "updated_at": time.Now()}).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionCanvasProjectStatus, "canvas_project", row.ID,
		gin.H{"app_id": appID, "status": req.Status, "reason": req.Reason})
	response.OK(c, gin.H{"ok": true, "status": req.Status})
}

// adminDeleteProject DELETE /api/admin/apps/:id/projects/:pid
//
// 与用户端共用 removeProjectCascade：硬删除工作区 + 长期文件 + 映射 + 执行面行 + DB 行，并写审计。
func adminDeleteProject(c *gin.Context) {
	appID, ok := parseUint(c.Param("id"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !requireAdminApp(c, appID) {
		return
	}
	row, err := loadAdminProject(appID, c.Param("pid"))
	if err != nil {
		failErr(c, err)
		return
	}
	ownerID, _ := acl.OwnerUserID(db.DB, row.ID)
	res, err := removeProjectCascade(c.Request.Context(), row.ID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionCanvasProjectDelete, "canvas_project", row.ID,
		gin.H{"app_id": appID, "user_id": ownerID, "name": row.Name})
	response.OK(c, gin.H{
		"ok":             true,
		"freedBytes":     res.FreedBytes,
		"deletedFiles":   res.DeletedFiles,
		"pendingDeletes": res.PendingDeletes,
	})
}

// adminProjectStats GET /api/admin/apps/:id/projects/stats
func adminProjectStats(c *gin.Context) {
	appID, ok := parseUint(c.Param("id"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !requireAdminApp(c, appID) {
		return
	}
	var total, disabled int64
	if err := db.DB.Model(&projectRow{}).Where("app_id = ?", appID).Count(&total).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	_ = db.DB.Model(&projectRow{}).
		Where("app_id = ? AND status = ?", appID, model.CanvasProjectStatusDisabled).Count(&disabled).Error
	// 存储占用实时汇总（路径索引关联不可变 blob 的大小）。
	var storage int64
	_ = db.DB.Model(&model.WorkspacePath{}).
		Joins("JOIN blobs b ON b.sha256 = workspace_paths.blob_id").
		Joins("JOIN canvas_projects cp ON cp.id = workspace_paths.project_id").
		Where("cp.app_id = ?", appID).
		Select("COALESCE(SUM(b.size),0)").Scan(&storage).Error
	response.OK(c, gin.H{"projects": total, "disabled": disabled, "storage_bytes": storage})
}

func loadAdminProject(appID uint64, projectID string) (*projectRow, error) {
	pid := strings.TrimSpace(projectID)
	if pid == "" || len(pid) > 26 {
		return nil, errs.CanvasProjectNotFound
	}
	var row projectRow
	err := db.DB.Where("id = ? AND app_id = ?", pid, appID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errs.CanvasProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// projectStorageBytes 汇总单个项目的存储占用（路径索引关联 blob 大小）。
func projectStorageBytes(projectID string) int64 {
	var size int64
	_ = db.DB.Model(&model.WorkspacePath{}).
		Joins("JOIN blobs b ON b.sha256 = workspace_paths.blob_id").
		Where("workspace_paths.project_id = ?", projectID).
		Select("COALESCE(SUM(b.size),0)").Scan(&size).Error
	return size
}

// storageBytesOf 批量汇总（避免列表页 N+1）。
func storageBytesOf(rows []projectRow) map[string]int64 {
	out := map[string]int64{}
	if len(rows) == 0 {
		return out
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	type agg struct {
		ProjectID string
		Total     int64
	}
	var results []agg
	_ = db.DB.Model(&model.WorkspacePath{}).
		Select("workspace_paths.project_id AS project_id, COALESCE(SUM(b.size),0) AS total").
		Joins("JOIN blobs b ON b.sha256 = workspace_paths.blob_id").
		Where("workspace_paths.project_id IN ?", ids).
		Group("workspace_paths.project_id").
		Scan(&results).Error
	for _, item := range results {
		out[item.ProjectID] = item.Total
	}
	return out
}

func toAdminView(row *projectRow, ownerID uint64, username string, storageBytes int64) adminProjectView {
	return adminProjectView{
		ID:           row.ID,
		AppID:        row.AppID,
		UserID:       ownerID,
		Username:     username,
		Name:         row.Name,
		Status:       row.Status,
		Revision:     row.Revision,
		StorageBytes: storageBytes,
		UpdatedAt:    row.UpdatedAt.UTC().Format(time.RFC3339),
		CreatedAt:    row.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// ownerIDsOfProjects 批量取项目 owner（project_members 为唯一真相）。
func ownerIDsOfProjects(rows []projectRow) map[string]uint64 {
	out := make(map[string]uint64, len(rows))
	if len(rows) == 0 {
		return out
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	var members []model.ProjectMember
	_ = db.DB.Select("project_id", "user_id").
		Where("project_id IN ? AND role = ?", ids, model.ProjectRoleOwner).
		Find(&members).Error
	for _, member := range members {
		out[member.ProjectID] = member.UserID
	}
	return out
}

func usernamesOfIDs(owners map[string]uint64) map[uint64]string {
	seen := map[uint64]struct{}{}
	ids := make([]uint64, 0, len(owners))
	for _, uid := range owners {
		if uid == 0 {
			continue
		}
		if _, ok := seen[uid]; ok {
			continue
		}
		seen[uid] = struct{}{}
		ids = append(ids, uid)
	}
	if len(ids) == 0 {
		return map[uint64]string{}
	}
	var users []model.User
	_ = db.DB.Select("id", "username").Where("id IN ?", ids).Find(&users).Error
	out := make(map[uint64]string, len(users))
	for _, user := range users {
		out[user.ID] = user.Username
	}
	return out
}

func usernameOf(uid uint64) string {
	var user model.User
	if err := db.DB.Select("id", "username").Where("id = ?", uid).First(&user).Error; err != nil {
		return ""
	}
	return user.Username
}

// parseUint 解析十进制无符号整数（路径/查询参数）。
func parseUint(raw string) (uint64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	var n uint64
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + uint64(r-'0')
	}
	return n, true
}
