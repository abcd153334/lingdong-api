package canvasapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/canvasjob"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/audit"
)

// 管理台「本地模型」页签：按应用作用域列出安装记录、启停权重，并安装/上传/卸载。
//
// 与用户侧的分工：权重是平台级资源，安装/启停/卸载只在这里做（并写审计）；
// 用户侧只能提交作业。下载与校验在 `local_model_store.go`，本文件只做管理面编排。

type adminLocalModelView struct {
	ModelID        string  `json:"model_id"`
	Version        string  `json:"version"`
	Enabled        bool    `json:"enabled"`
	VolumePath     string  `json:"volume_path,omitempty"`
	LongTermFileID *uint64 `json:"longterm_file_id,omitempty"`
	InstalledAt    string  `json:"installed_at"`
}

// localModelQuotaView 是当前生效的配额（只读投影；数值只在执行侧各定义一次）。
type localModelQuotaView struct {
	Concurrency  int            `json:"concurrency"`
	KindLimits   map[string]int `json:"kind_limits"`
	JobSeconds   int            `json:"job_seconds"`
	DailyMinutes int            `json:"daily_minutes"`
}

// adminLocalModels GET /api/admin/apps/:id/local-models
func adminLocalModels(c *gin.Context) {
	appID, ok := parseUint(c.Param("id"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !requireAdminApp(c, appID) {
		return
	}
	var rows []model.CanvasLocalModel
	if err := db.DB.WithContext(c.Request.Context()).
		Where("app_id = ?", appID).Order("model_id ASC").Find(&rows).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	items := make([]adminLocalModelView, 0, len(rows))
	for i := range rows {
		items = append(items, adminLocalModelView{
			ModelID:        rows[i].ModelID,
			Version:        rows[i].Version,
			Enabled:        rows[i].Enabled,
			VolumePath:     rows[i].VolumePath,
			LongTermFileID: rows[i].LongTermFileID,
			InstalledAt:    rows[i].InstalledAt.UTC().Format(time.RFC3339),
		})
	}
	response.OK(c, gin.H{
		"models": items,
		// 当前平台可安装的目录投影：管理台据此渲染清单与下载源（与安装接口同一判据）。
		"catalog": installableLocalModelAssets(serverPlatform()),
		// 正在进行的安装进度（进程内状态；重启后条目消失即回到未安装）。
		"installs": localModelInstalls(appID),
		"quota": localModelQuotaView{
			Concurrency:  localModelMaxConcurrency(),
			KindLimits:   localModelKindLimits,
			JobSeconds:   int(canvasjob.LocalModelJobMaxDuration.Seconds()),
			DailyMinutes: localModelDailyMinutes,
		},
	})
}

// adminSetLocalModelEnabled PATCH /api/admin/apps/:id/local-models/:modelId
//
// 启停只改 `enabled`：能力派生读「安装记录 ∧ enabled」，不存在第二套开关。
func adminSetLocalModelEnabled(c *gin.Context) {
	appID, ok := parseUint(c.Param("id"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !requireAdminApp(c, appID) {
		return
	}
	modelID := strings.TrimSpace(c.Param("modelId"))
	if modelID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	release, err := holdLocalModel(appID, modelID)
	if err != nil {
		response.FailDef(c, errs.CanvasLocalModelInstalling)
		return
	}
	defer release()
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !jsonBody(c, &req) {
		return
	}
	if req.Enabled == nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	ctx := c.Request.Context()
	var row model.CanvasLocalModel
	if err := db.DB.WithContext(ctx).Where("app_id = ? AND model_id = ?", appID, modelID).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.FailDef(c, errs.NotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	if err := db.DB.WithContext(ctx).Model(&model.CanvasLocalModel{}).
		Where("id = ?", row.ID).Update("enabled", *req.Enabled).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionCanvasLocalModelStatus, "canvas_local_model", row.ModelID,
		gin.H{"app_id": appID, "version": row.Version, "enabled": *req.Enabled})
	response.OK(c, gin.H{"ok": true, "enabled": *req.Enabled})
}

// adminLocalModelTarget 解析管理面本地模型端点的应用与模型参数。
func adminLocalModelTarget(c *gin.Context) (uint64, string, bool) {
	appID, ok := parseUint(c.Param("id"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return 0, "", false
	}
	if !requireAdminApp(c, appID) {
		return 0, "", false
	}
	modelID := strings.TrimSpace(c.Param("modelId"))
	if modelID == "" {
		response.FailDef(c, errs.InvalidParam)
		return 0, "", false
	}
	return appID, modelID, true
}

// failLocalModelStore 把安装链路的失败翻译成错误码：每种失败对应一种处置动作
// （换模型 / 查网络或改上传 / 换文件 / 先卸主模型），不能合成一个「安装失败」。
func failLocalModelStore(c *gin.Context, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, errLocalModelUnknown):
		response.FailDef(c, errs.CanvasLocalModelUnknown)
	case errors.Is(err, errLocalModelSourceUnknown):
		response.FailDef(c, errs.InvalidParam)
	case errors.Is(err, errLocalModelVerify):
		response.FailDef(c, errs.CanvasLocalModelVerifyFailed)
	case errors.Is(err, errLocalModelDownload):
		response.FailDef(c, errs.CanvasLocalModelDownloadFailed)
	case errors.As(err, &tooLarge):
		response.FailDef(c, errs.FileTooLarge)
	default:
		response.FailDef(c, errs.Internal)
	}
}

// commitLocalModelInstall 落盘成功后写安装记录、清掉版本变更残留的旧文件并审计。
func commitLocalModelInstall(ctx context.Context, operator, appID uint64, asset localModelAsset, previous string, detail gin.H) error {
	if err := saveLocalModelRecord(ctx, appID, asset); err != nil {
		return err
	}
	if previous != "" && previous != asset.FileName {
		dropUnreferencedLocalModelFile(ctx, appID, localModelsRoot(), previous)
	}
	audit.RecordOrWarn(db.DB, operator, audit.ActionCanvasLocalModelInstall, "canvas_local_model", asset.ID, detail)
	return nil
}

// adminInstallLocalModel POST /api/admin/apps/:id/local-models/:modelId/install?sourceId=
//
// 异步安装：请求只做同步校验（模型可安装 / 源合法 / 权重卷可写 / 闭包键原子占用 / 全局上限），随即返回；
// 依赖闭包由服务端按「缺失依赖 → 主模型」顺序在后台安装，进度并入列表响应的 `installs`。
// `sourceId` 省略或为空时自动换源；指定源时，该资产没有这个源就退回自动换源。
func adminInstallLocalModel(c *gin.Context) {
	appID, modelID, ok := adminLocalModelTarget(c)
	if !ok {
		return
	}
	platform := serverPlatform()
	asset, err := findInstallableAsset(platform, modelID)
	if err != nil {
		failLocalModelStore(c, err)
		return
	}
	sourceID := strings.TrimSpace(c.Query("sourceId"))
	if sourceID != "" && !localModelSourceExists(platform, sourceID) {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	root := localModelsRoot()
	if err := ensureLocalModelsRootWritable(root); err != nil {
		failLocalModelStore(c, err)
		return
	}
	ctx := c.Request.Context()
	ids, err := installedLocalModelIDs(ctx, appID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	installed := make(map[string]bool, len(ids))
	for _, id := range ids {
		installed[id] = true
	}
	plan, err := planLocalModelInstall(installableLocalModelAssets(platform), installed, modelID)
	if err != nil {
		failLocalModelStore(c, err)
		return
	}
	modelIDs := make([]string, 0, len(plan))
	for _, item := range plan {
		modelIDs = append(modelIDs, item.ID)
	}
	if err := tryBeginLocalModelInstall(appID, modelID, modelIDs); err != nil {
		response.FailDef(c, errs.CanvasLocalModelInstalling)
		return
	}
	cleanupStaleLocalModelTemps(root, localModelInstallStateTTL)
	operator := c.GetUint64("user_id")
	audit.RecordOrWarn(db.DB, operator, audit.ActionCanvasLocalModelInstall, "canvas_local_model", modelID,
		gin.H{"app_id": appID, "version": asset.Version, "event": "started", "source_id": sourceID})
	go runLocalModelInstallTask(appID, operator, asset, plan, sourceID)
	response.OK(c, gin.H{"ok": true, "started": true})
}

// runLocalModelInstallTask 后台安装依赖闭包：逐资产下载校验 → 写记录 → 审计。
//
// 占用与进度都由状态表维护；失败时保留原因供管理台展示与换源重试，成功即清掉条目。
func runLocalModelInstallTask(appID, operator uint64, target localModelAsset, plan []localModelAsset, sourceID string) {
	key := localModelInstallKey(appID, target.ID)
	var total int64
	for _, asset := range plan {
		total += asset.Size
	}
	updateLocalModelInstall(key, func(state *localModelInstallState) {
		state.Total = total
		state.Phase = localModelPhaseDownloading
	})
	var completed int64
	for _, asset := range plan {
		requested := sourceID
		if requested != "" && !hasLocalModelSource(asset, requested) {
			requested = ""
		}
		updateLocalModelInstall(key, func(state *localModelInstallState) {
			state.Current = asset.ID
			state.SourceID = requested
			state.Received = completed
			state.Phase = localModelPhaseDownloading
		})
		ctx, cancel := context.WithTimeout(context.Background(), localModelDownloadTimeout)
		hit, err := installLocalModelAsset(ctx, localModelHTTPClient(), localModelsRoot(), asset, requested,
			func(phase string) {
				updateLocalModelInstall(key, func(state *localModelInstallState) { state.Phase = phase })
			},
			func(received int64) {
				updateLocalModelInstall(key, func(state *localModelInstallState) { state.Received = completed + received })
			})
		cancel()
		if err == nil {
			previous := localModelVolumePath(context.Background(), appID, asset.ID)
			err = commitLocalModelInstall(context.Background(), operator, appID, asset, previous, gin.H{
				"app_id": appID, "version": asset.Version, "sha256": asset.SHA256,
				"via": "download", "source_id": hit, "event": "succeeded",
			})
		}
		if err != nil {
			audit.RecordOrWarn(db.DB, operator, audit.ActionCanvasLocalModelInstall, "canvas_local_model", asset.ID,
				gin.H{"app_id": appID, "version": asset.Version, "event": "failed", "error": err.Error()})
			finishLocalModelInstall(key, err)
			return
		}
		completed += asset.Size
		updateLocalModelInstall(key, func(state *localModelInstallState) {
			state.Received = completed
			state.SourceID = hit
		})
	}
	finishLocalModelInstall(key, nil)
}

// adminUploadLocalModel POST /api/admin/apps/:id/local-models/:modelId/upload
//
// multipart 上传（内网或下载源不可达的部署用）：与下载共用同一套 size + sha256 校验与原子落盘。
func adminUploadLocalModel(c *gin.Context) {
	appID, modelID, ok := adminLocalModelTarget(c)
	if !ok {
		return
	}
	asset, err := findInstallableAsset(serverPlatform(), modelID)
	if err != nil {
		failLocalModelStore(c, err)
		return
	}
	release, err := holdLocalModel(appID, modelID)
	if err != nil {
		response.FailDef(c, errs.CanvasLocalModelInstalling)
		return
	}
	defer release()
	header, err := c.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.FailDef(c, errs.FileTooLarge)
			return
		}
		response.FailDef(c, errs.InvalidParam)
		return
	}
	file, err := header.Open()
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	defer file.Close()
	ctx := c.Request.Context()
	previous := localModelVolumePath(ctx, appID, modelID)
	if err := writeVerified(localModelsRoot(), asset.FileName, asset.Size, asset.SHA256, file, nil); err != nil {
		failLocalModelStore(c, err)
		return
	}
	if err := commitLocalModelInstall(ctx, c.GetUint64("user_id"), appID, asset, previous, gin.H{
		"app_id": appID, "version": asset.Version, "sha256": asset.SHA256, "via": "upload",
	}); err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// adminUninstallLocalModel DELETE /api/admin/apps/:id/local-models/:modelId
//
// 先删记录再删文件：删文件失败只会留下无人引用的残留（下次安装会复用或覆盖），
// 反过来则会留下「已安装但文件没了」的记录，能力位与实际不一致。
func adminUninstallLocalModel(c *gin.Context) {
	appID, modelID, ok := adminLocalModelTarget(c)
	if !ok {
		return
	}
	release, err := holdLocalModel(appID, modelID)
	if err != nil {
		response.FailDef(c, errs.CanvasLocalModelInstalling)
		return
	}
	defer release()
	ctx := c.Request.Context()
	var row model.CanvasLocalModel
	if err := db.DB.WithContext(ctx).
		Where("app_id = ? AND model_id = ?", appID, modelID).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.FailDef(c, errs.NotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	installed, err := installedLocalModelIDs(ctx, appID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if dependents := localModelDependents(modelID, installed, localModelAssetsFor(serverPlatform())); len(dependents) > 0 {
		response.FailDef(c, errs.CanvasLocalModelInUse)
		return
	}
	if !isPlainFileName(row.VolumePath) {
		response.FailDef(c, errs.Internal)
		return
	}
	if err := deleteLocalModelRecord(ctx, appID, modelID); err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	_ = os.Remove(filepath.Join(localModelsRoot(), row.VolumePath))
	removeLocalModelTemps(localModelsRoot(), row.VolumePath)
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionCanvasLocalModelUninstall, "canvas_local_model", row.ModelID,
		gin.H{"app_id": appID, "version": row.Version})
	response.OK(c, gin.H{"ok": true})
}
