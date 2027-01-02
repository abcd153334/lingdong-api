package canvasapi

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/docengine"
	"lingdong-api/internal/collab/policy"
	"lingdong-api/internal/collab/realtime"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/storageusage"
)

// projectRow 是 `canvas_projects` 的行类型（别名，避免各处重复写 model. 前缀）。
type projectRow = model.CanvasProject

// projectView 是用户侧项目视图（Web 适配器按它组装 ProjectRef / RecentProjectEntry）。
type projectView struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Mode         string         `json:"mode"`
	Origin       string         `json:"origin"`
	CloudID      string         `json:"cloudId"`
	EpisodeCount int            `json:"episodeCount"`
	Settings     map[string]any `json:"settings"`
	Revision     int64          `json:"revision"`
	Status       int16          `json:"status"`
	CoverPath    string         `json:"coverPath"`
	UpdatedAt    string         `json:"updatedAt"`
	CreatedAt    string         `json:"createdAt"`
	LastOpenedAt string         `json:"lastOpenedAt,omitempty"`
	// 团队协作字段：项目列表团队标签/角色/筛选的数据来源。
	Role                    string                        `json:"role,omitempty"`
	OwnerID                 uint64                        `json:"ownerId,omitempty"`
	OwnerName               string                        `json:"ownerName,omitempty"`
	MemberCount             int                           `json:"memberCount"`
	IsTeam                  bool                          `json:"isTeam"`
	MemberGenerationEnabled bool                          `json:"memberGenerationEnabled"`
	MemberGenerationPolicy  policy.MemberGenerationPolicy `json:"memberGenerationPolicy"`
	PayerMode               string                        `json:"payerMode"`
}

func toView(p *projectRow, coverPath string) projectView {
	pol := normalizedMemberPolicy(p.MemberGenerationPolicy)
	lastOpenedAt := ""
	if p.LastOpenedAt != nil {
		lastOpenedAt = p.LastOpenedAt.UTC().Format(time.RFC3339)
	}
	return projectView{
		ID:                      p.ID,
		Name:                    p.Name,
		Mode:                    "canvas",
		Origin:                  "cloud",
		CloudID:                 p.ID,
		EpisodeCount:            0,
		Settings:                projectSettings([]byte(p.Settings)),
		Revision:                p.Revision,
		Status:                  p.Status,
		CoverPath:               coverPath,
		UpdatedAt:               p.UpdatedAt.UTC().Format(time.RFC3339),
		CreatedAt:               p.CreatedAt.UTC().Format(time.RFC3339),
		LastOpenedAt:            lastOpenedAt,
		MemberGenerationEnabled: p.MemberGenerationEnabled,
		MemberGenerationPolicy:  pol,
		PayerMode:               pol.PayerMode,
	}
}

// applyTeamMeta 把团队成员摘要填进视图（不改变其他字段语义）。
func applyTeamMeta(v *projectView, m teamMeta) {
	v.Role = m.Role
	v.OwnerID = m.OwnerID
	v.OwnerName = m.OwnerName
	v.MemberCount = m.MemberCount
	v.IsTeam = m.MemberCount > 1
}

// defaultAppID 取当前部署的默认应用（slug=default；缺失时取最早创建的应用）。
//
// 为什么需要它：管理台按 `app_id` 隔离项目列表，若创建时恒写 0，管理台永远查不到
// 任何项目，等于「有页签没数据」。取默认应用是单应用部署下唯一自洽的选择；
// 多应用部署时由调用方显式传 `app_id`（创建接口支持）。
func defaultAppID() uint64 {
	var app model.App
	if err := db.DB.Where("slug = ?", "default").First(&app).Error; err == nil {
		return app.ID
	}
	if err := db.DB.Order("id ASC").First(&app).Error; err == nil {
		return app.ID
	}
	return 0
}

// loadProject 是画布接口统一的成员 ACL 项目入口。
//
// 权限唯一来源是 project_members（经 collab/acl）：非成员与项目不存在统一
// 返回 CanvasProjectNotFound，避免 IDOR 探测；停用项目由 ACL 统一返回
// CanvasProjectDisabled；成员缺能力返回 Forbidden。
func loadProject(userID uint64, projectID, capability string) (*projectRow, error) {
	acc, err := acl.RequireCapability(db.DB, userID, projectID, capability)
	if err != nil {
		return nil, err
	}
	var p projectRow
	if err := db.DB.Where("id = ?", acc.Project.ID).First(&p).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.CanvasProjectNotFound
		}
		return nil, err
	}
	return &p, nil
}

// bumpRevision 递增项目级 revision 并刷新 updated_at。
//
// 路径/输出/封面/设置写入都必须递增它：客户端据此感知投影变化。
func bumpRevision(tx *gorm.DB, projectID string) (int64, error) {
	if err := tx.Model(&projectRow{}).Where("id = ?", projectID).
		Updates(map[string]any{
			"revision":   gorm.Expr("revision + 1"),
			"updated_at": time.Now(),
		}).Error; err != nil {
		return 0, err
	}
	var row projectRow
	if err := tx.Select("revision").Where("id = ?", projectID).First(&row).Error; err != nil {
		return 0, err
	}
	return row.Revision, nil
}

// rematerialize 在设置变更后重写 project.json（投影）。
func rematerialize(projectID string) {
	var p projectRow
	if err := db.DB.Where("id = ?", projectID).First(&p).Error; err != nil {
		return
	}
	ownerID, err := acl.OwnerUserID(db.DB, projectID)
	if err != nil {
		return
	}
	_ = syncProjectJson(&p, ownerID)
}

/* -------------------------------------------------------------------- 处理器 */

// listProjects GET /api/canvas/projects
func listProjects(c *gin.Context) {
	uid := c.GetUint64("user_id")
	var rows []projectRow
	// 按成员关系列出（owner 与受邀成员都能看到）；停用项目仍出现，前端标注状态。
	// 最近活跃时间与客户端同口径：max(last_opened_at, updated_at)，缺省回退 updated_at。
	if err := db.DB.Model(&projectRow{}).
		Joins("JOIN project_members pm ON pm.project_id = canvas_projects.id AND pm.user_id = ?", uid).
		Order("GREATEST(COALESCE(canvas_projects.last_opened_at, canvas_projects.updated_at), canvas_projects.updated_at) DESC, canvas_projects.updated_at DESC, canvas_projects.id DESC").Limit(200).Find(&rows).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	ids := make([]string, 0, len(rows))
	for i := range rows {
		ids = append(ids, rows[i].ID)
	}
	covers := coverPathsOf(ids)
	metas := loadTeamMetaForProjects(db.DB, uid, ids)
	out := make([]projectView, 0, len(rows))
	for i := range rows {
		v := toView(&rows[i], covers[rows[i].ID])
		applyTeamMeta(&v, metas[rows[i].ID])
		out = append(out, v)
	}
	response.OK(c, out)
}

type createProjectReq struct {
	Name           string         `json:"name"`
	Mode           string         `json:"mode"`
	AspectRatio    string         `json:"aspectRatio"`
	StyleName      string         `json:"styleName"`
	CanvasSettings map[string]any `json:"canvasSettings"`
	AppID          uint64         `json:"appId"`
}

// createProject POST /api/canvas/projects
func createProject(c *gin.Context) {
	uid := c.GetUint64("user_id")
	var req createProjectReq
	if !jsonBody(c, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "未命名画布"
	}
	if len([]rune(name)) > 120 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	appID := req.AppID
	if appID == 0 {
		appID = defaultAppID()
	}
	settings := map[string]any{}
	creationDefaults := projectCreationCanvasDefaults(c.Request.Context(), uid)
	settings["canvas"] = mergeNestedSlotSettings(creationDefaults, req.CanvasSettings)
	if req.AspectRatio != "" {
		settings["aspectRatio"] = req.AspectRatio
	}
	if req.StyleName != "" {
		settings["styleName"] = req.StyleName
	}
	if settings == nil {
		settings = map[string]any{}
	}
	p, err := insertProjectWithOwner(uid, appID, name, settings)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	// 新建项目在创建事务内落地默认画布，进入画布前即存在；失败级联清理，避免留半项目。
	if err := seedDefaultCanvasDoc(p.ID); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if _, cleanupErr := removeProjectCascade(cleanupCtx, p.ID); cleanupErr != nil {
			logger.L().Warn("新建项目默认画布失败后清理项目失败",
				zap.String("project_id", p.ID),
				zap.Error(cleanupErr))
		}
		cancel()
		response.FailDef(c, errs.Internal)
		return
	}
	v := toView(p, coverPathOf(p.ID))
	applyTeamMeta(&v, loadTeamMetaForProjects(db.DB, uid, []string{p.ID})[p.ID])
	response.OK(c, v)
}

// defaultCanvasRecord 返回新建画布的默认画布记录，与客户端本地创建的初始画布结构一致。
func defaultCanvasRecord() docengine.CanvasRecord {
	return docengine.CanvasRecord{
		ID:       "画布1.json",
		Name:     "画布1",
		Viewport: docengine.CanvasViewport{X: 0, Y: 0, Zoom: 1},
		Nodes:    make([]docengine.CanvasNodeRecord, 0),
		Edges:    make([]docengine.CanvasEdgeRecord, 0),
	}
}

// seedDefaultCanvasDoc 把默认画布写入新项目初始 userDoc 快照（幂等由 SeedInitialDoc 保证）。
func seedDefaultCanvasDoc(projectID string) error {
	state, err := encodeCanvasDocState([]docengine.CanvasRecord{defaultCanvasRecord()})
	if err != nil {
		return err
	}
	if len(state) == 0 {
		return nil
	}
	return realtime.NewPGRoomStore(db.DB).SeedInitialDoc(projectID, state)
}

// insertProjectWithOwner 是云端项目新建的唯一实现（用户建项目与作品导入共用）：
// 项目行 + owner 成员同事务创建，再物化 project.json；任一步失败不留半项目。
func insertProjectWithOwner(uid, appID uint64, name string, settings map[string]any) (*projectRow, error) {
	if settings == nil {
		settings = map[string]any{}
	}
	raw, err := model.NewJSON(settings)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	p := projectRow{
		ID:        ulid.New(),
		AppID:     appID,
		Name:      name,
		Settings:  raw,
		Status:    model.CanvasProjectStatusEnabled,
		Revision:  1,
		CreatedAt: now,
		UpdatedAt: now,
	}
	// 项目与 owner 成员记录在同一事务创建：新权限裁决只认 project_members，
	// 分开写会出现「项目已存在但创建者被判定为非成员」的半状态。
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&p).Error; err != nil {
			return err
		}
		return tx.Create(&model.ProjectMember{
			ProjectID: p.ID,
			UserID:    uid,
			Role:      model.ProjectRoleOwner,
			JoinedAt:  now,
			UpdatedAt: now,
		}).Error
	}); err != nil {
		return nil, err
	}
	if err := syncProjectJson(&p, uid); err != nil {
		// 物化失败：回滚 DB 行，避免「列表里有个打不开的项目」。
		db.DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("project_id = ?", p.ID).Delete(&model.ProjectMember{}).Error; err != nil {
				return err
			}
			return tx.Delete(&projectRow{}, "id = ?", p.ID).Error
		})
		return nil, err
	}
	return &p, nil
}

// getProject GET /api/canvas/projects/:pid
func getProject(c *gin.Context) {
	uid := c.GetUint64("user_id")
	acc, err := acl.Resolve(db.DB, uid, c.Param("pid"))
	if err != nil {
		failErr(c, err)
		return
	}
	// acl.Resolve 只投影权限所需列；视图需要 revision/settings/时间等完整字段，必须重查整行。
	var p projectRow
	if err := db.DB.Where("id = ?", acc.Project.ID).First(&p).Error; err != nil {
		failErr(c, err)
		return
	}
	v := toView(&p, coverPathOf(p.ID))
	applyTeamMeta(&v, loadTeamMetaForProjects(db.DB, uid, []string{p.ID})[p.ID])
	response.OK(c, v)
}

type patchProjectReq struct {
	Name     *string        `json:"name"`
	Settings map[string]any `json:"settings"`
}

// patchProject PATCH /api/canvas/projects/:pid
func patchProject(c *gin.Context) {
	uid := c.GetUint64("user_id")
	acc, err := acl.RequireCapability(db.DB, uid, c.Param("pid"), acl.CapSettings)
	if err != nil {
		failErr(c, err)
		return
	}
	p := acc.Project
	var req patchProjectReq
	if !jsonBody(c, &req) {
		return
	}
	updates := map[string]any{"updated_at": time.Now()}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || len([]rune(name)) > 120 {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		updates["name"] = name
	}
	if req.Settings != nil {
		merged := mergeProjectSettingsFields(projectSettings([]byte(p.Settings)), req.Settings)
		raw, err := model.NewJSON(merged)
		if err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		updates["settings"] = raw
	}
	// 改名/改设置不递增内容 revision：revision 只表示工作区文件变更，
	// 元数据变化由 `updated_at` 与项目行本身传递（否则改名会被当成内容变更）。
	if err := db.DB.Model(&projectRow{}).Where("id = ?", p.ID).Updates(updates).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	rematerialize(p.ID)
	var fresh projectRow
	if err := db.DB.Where("id = ?", p.ID).First(&fresh).Error; err != nil {
		failErr(c, err)
		return
	}
	v := toView(&fresh, coverPathOf(fresh.ID))
	applyTeamMeta(&v, loadTeamMetaForProjects(db.DB, uid, []string{fresh.ID})[fresh.ID])
	response.OK(c, v)
}

// touchProject POST /api/canvas/projects/:pid/touch
//
// 记录用户打开/关闭项目时间（用于首页最近项目排序；不改内容 updated_at、不递增 revision、不重物化）。
// 任何有效成员（含只读 viewer）均可 touch；停用/非成员由 ACL 统一拒绝，客户端静默忽略。
func touchProject(c *gin.Context) {
	uid := c.GetUint64("user_id")
	acc, err := acl.RequireCapability(db.DB, uid, c.Param("pid"), acl.CapRead)
	if err != nil {
		failErr(c, err)
		return
	}
	now := time.Now()
	// UpdateColumn 跳过 GORM 自动更新时间/钩子：不能污染内容 updated_at。
	if err := db.DB.Model(&projectRow{}).
		Where("id = ?", acc.Project.ID).
		UpdateColumn("last_opened_at", now).Error; err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"lastOpenedAt": now.UTC().Format(time.RFC3339)})
}

// deleteProject DELETE /api/canvas/projects/:pid
//
// 硬删除：取消执行面 → 事务内锁项目行、清协作域映射/任务/队列/项目行 → 登记无引用 blob 待回收。
// 幂等：项目行不存在时也清理残留（半删目录、孤儿映射），重复删除返回成功。
func deleteProject(c *gin.Context) {
	uid := c.GetUint64("user_id")
	pid := strings.TrimSpace(c.Param("pid"))
	if pid == "" || len(pid) > 26 {
		response.FailDef(c, errs.CanvasProjectNotFound)
		return
	}
	// 存在则必须由 owner 删除；不存在也允许继续做幂等清理。
	if acc, err := acl.Resolve(db.DB, uid, pid); err != nil {
		if !errors.Is(err, errs.CanvasProjectNotFound) {
			failErr(c, err)
			return
		}
	} else if !acc.IsOwner() {
		response.FailDef(c, errs.Forbidden)
		return
	}
	res, err := removeProjectCascade(c.Request.Context(), pid)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{
		"ok":             true,
		"freedBytes":     res.FreedBytes,
		"deletedFiles":   res.DeletedFiles,
		"pendingDeletes": res.PendingDeletes,
	})
}

// failErr 把 errs.Def 与内部错误分开处理。
func failErr(c *gin.Context, err error) {
	if errors.Is(err, storageusage.ErrStorageDisabled) {
		response.FailDefMsg(c, errs.StorageDisabled, storageusage.FormatQuotaMessage(err, 0))
		return
	}
	if errors.Is(err, storageusage.ErrQuotaExceeded) {
		response.FailDefMsg(c, errs.CanvasStorageQuota, storageusage.FormatQuotaMessage(err, 0))
		return
	}
	var def errs.Def
	if errors.As(err, &def) {
		response.FailDef(c, def)
		return
	}
	fail(c, err)
}
