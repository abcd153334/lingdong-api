package canvasapi

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm/clause"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

// 本文件是本地模型权重的**分发与安装服务**（管理面调用的存储层）。
//
// 四条边界：
//  1. 下载入口只有内嵌目录里的白名单源：HTTPS、无凭据、无显式端口，跳转逐跳校验，
//     不接受任何用户提供的 URL（防 SSRF）。规则与桌面 `streamAsset` 同一套。
//  2. 权重只落在权重卷根目录，文件名必须是目录里的纯文件名；先写临时文件、
//     校验 size + sha256 通过后再原子改名，卷上不会出现半成品。
//  3. 安装记录只存 `model_id/version/volume_path/enabled/installed_at`：
//     size/sha256/fileName 的真相在目录里，不在这里再存一份。
//  4. 目录是生成物（根仓 `scripts/sync-canvas-local-models.mjs`），`requires`/`runtime`
//     已在生成期求值；这里只按平台过滤，不推导第二套依赖规则。

//go:embed local-model-catalog.json
var localModelCatalogJSON []byte

const (
	// localModelMaxRedirects 是下载链允许的跳转次数（与桌面一致）。
	localModelMaxRedirects = 5
	// localModelDownloadTimeout 是单次安装的总时限（含换源重试）。
	localModelDownloadTimeout = 30 * time.Minute
)

// 安装链路的失败：前四种各对应一个专门错误码（客户端动作不同）；
// 源 id 非法落 InvalidParam，权重卷不可写落 Internal。
var (
	errLocalModelUnknown       = errors.New("canvas: 本地模型不在当前平台目录中")
	errLocalModelSourceUnknown = errors.New("canvas: 下载源不在目录白名单中")
	errLocalModelDownload      = errors.New("canvas: 权重下载失败")
	errLocalModelVerify        = errors.New("canvas: 权重与模型目录不符")
	errLocalModelStorage       = errors.New("canvas: 权重卷不可写")
)

type localModelSource struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	URL   string `json:"url"`
}

// localModelAsset 是生成目录的单条投影（全平台清单，按 platform 过滤）。
type localModelAsset struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	DisplayName string             `json:"displayName"`
	Version     string             `json:"version"`
	FileName    string             `json:"fileName"`
	Size        int64              `json:"size"`
	SHA256      string             `json:"sha256"`
	Sources     []localModelSource `json:"sources"`
	Internal    bool               `json:"internal"`
	Runtime     string             `json:"runtime"`
	Requires    []string           `json:"requires"`
	// Platform 为空串表示全平台通用。
	Platform string `json:"platform"`
	// ServerRunnable 由生成期扫描求值：服务端执行器是否会调用该模型（Go 侧不维护模型 id 清单）。
	ServerRunnable bool `json:"serverRunnable"`
}

var (
	localModelCatalogOnce sync.Once
	localModelCatalogAll  []localModelAsset
	localModelCatalogErr  error
)

// localModelCatalog 解析内嵌目录（只解析一次）。
func localModelCatalog() ([]localModelAsset, error) {
	localModelCatalogOnce.Do(func() {
		var doc struct {
			Schema int               `json:"schema"`
			Assets []localModelAsset `json:"assets"`
		}
		if err := json.Unmarshal(localModelCatalogJSON, &doc); err != nil {
			localModelCatalogErr = fmt.Errorf("canvas: 本地模型目录解析失败: %w", err)
			return
		}
		localModelCatalogAll = doc.Assets
	})
	return localModelCatalogAll, localModelCatalogErr
}

// serverPlatform 是本进程的平台键，与目录的 `${platform}-${arch}` 同形（Go 与 Node 的命名不同）。
func serverPlatform() string {
	goos, arch := runtime.GOOS, runtime.GOARCH
	switch goos {
	case "windows":
		goos = "win32"
	}
	switch arch {
	case "amd64":
		arch = "x64"
	case "386":
		arch = "ia32"
	}
	return goos + "-" + arch
}

// localModelAssetsFor 指定平台可用的资产：同 id 只保留该平台的构建（与 shared `localModelAssetsFor` 同口径）。
func localModelAssetsFor(platform string) []localModelAsset {
	all, err := localModelCatalog()
	if err != nil {
		return nil
	}
	out := make([]localModelAsset, 0, len(all))
	for _, asset := range all {
		if asset.Platform == "" || asset.Platform == platform {
			out = append(out, asset)
		}
	}
	return out
}

// dependenciesAvailable 依赖是否都在当前平台可安装（缺构建或服务端执行器不调用的依赖，装了也跑不起来）。
func dependenciesAvailable(asset localModelAsset, byID map[string]localModelAsset) bool {
	for _, dep := range asset.Requires {
		if _, ok := byID[dep]; !ok {
			return false
		}
	}
	return true
}

// installableLocalModelAssets 当前平台可安装的资产（**唯一判据**，安装与管理台清单共用）。
//
// 三种情况都算「不可安装」：服务端执行器不调用（`serverRunnable` 为假）、依赖在当前平台不可安装、
// 文件名不是纯文件名。
func installableLocalModelAssets(platform string) []localModelAsset {
	assets := localModelAssetsFor(platform)
	byID := make(map[string]localModelAsset, len(assets))
	for _, asset := range assets {
		if asset.ServerRunnable && isPlainFileName(asset.FileName) {
			byID[asset.ID] = asset
		}
	}
	out := make([]localModelAsset, 0, len(assets))
	for _, asset := range assets {
		if _, ok := byID[asset.ID]; ok && dependenciesAvailable(asset, byID) {
			out = append(out, asset)
		}
	}
	return out
}

// findInstallableAsset 取当前平台可安装的资产；目录里没有或不可安装都返回 errLocalModelUnknown。
func findInstallableAsset(platform, id string) (localModelAsset, error) {
	for _, asset := range installableLocalModelAssets(platform) {
		if asset.ID == id {
			return asset, nil
		}
	}
	return localModelAsset{}, errLocalModelUnknown
}

// isPlainFileName 只接受不含任何路径成分的文件名（权重只落在卷根）。
func isPlainFileName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		filepath.Base(name) == name && !strings.ContainsAny(name, `/\`)
}

// localModelsRoot 是权重卷在本进程的挂载点（执行节点只读挂同一路径）。
func localModelsRoot() string {
	if raw := strings.TrimSpace(os.Getenv("LD_CANVAS_LOCAL_MODELS_ROOT")); raw != "" {
		return raw
	}
	return "/models"
}

// fileMatches 校验已落盘文件的大小与 sha256（损坏或旧版本都返回 false）。
func fileMatches(path string, size int64, sha string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return false
	}
	return hex.EncodeToString(hash.Sum(nil)) == sha
}

// localModelTempPrefix 是某个权重的临时文件前缀：随机后缀保证并发安全，带文件名保证可按模型归属清理。
func localModelTempPrefix(fileName string) string {
	return ".model-" + fileName + "-"
}

// ensureLocalModelsRoot 建权重根目录（安装预检与落盘共用同一段建目录逻辑）。
func ensureLocalModelsRoot(root string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("%w: %v", errLocalModelStorage, err)
	}
	return nil
}

// ensureLocalModelsRootWritable 预检权重卷可写：建目录 + 建/删探针文件（异步安装前快速失败）。
func ensureLocalModelsRootWritable(root string) error {
	if err := ensureLocalModelsRoot(root); err != nil {
		return err
	}
	probe, err := os.CreateTemp(root, ".model-probe-*.tmp")
	if err != nil {
		return fmt.Errorf("%w: %v", errLocalModelStorage, err)
	}
	name := probe.Name()
	probe.Close()
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("%w: %v", errLocalModelStorage, err)
	}
	return nil
}

// progressWriter 累计已写入字节并按节流间隔回调进度（首尾各回调一次）。
type progressWriter struct {
	dest       io.Writer
	received   int64
	last       time.Time
	onProgress func(received int64)
}

func (w *progressWriter) Write(p []byte) (int, error) {
	n, err := w.dest.Write(p)
	w.received += int64(n)
	if now := time.Now(); w.last.IsZero() || now.Sub(w.last) >= localModelProgressInterval {
		w.last = now
		w.onProgress(w.received)
	}
	return n, err
}

// flush 补一次末次回调：进度收尾不靠节流。
func (w *progressWriter) flush() {
	w.last = time.Now()
	w.onProgress(w.received)
}

// writeVerified 把 src 流式写入卷根下的临时文件，size + sha256 校验通过后原子改名为最终文件名。
//
// 落盘失败统一包成 errLocalModelStorage（重试换源没有意义）；内容不符是 errLocalModelVerify；
// 读 src 的错误原样透传（下载端据此换源，上传端据此识别 413）。
// onProgress 回报已落盘字节（上传传 nil）。
func writeVerified(root, fileName string, size int64, sha string, src io.Reader, onProgress func(received int64)) error {
	if err := ensureLocalModelsRoot(root); err != nil {
		return err
	}
	temp, err := os.CreateTemp(root, localModelTempPrefix(fileName)+"*.tmp")
	if err != nil {
		return fmt.Errorf("%w: %v", errLocalModelStorage, err)
	}
	tempPath := temp.Name()
	// 改名成功后该路径已不存在；失败时清掉半成品。
	defer os.Remove(tempPath)
	hash := sha256.New()
	dest := io.Writer(temp)
	var counter *progressWriter
	if onProgress != nil {
		counter = &progressWriter{dest: temp, onProgress: onProgress}
		dest = counter
	}
	written, readErr := io.Copy(io.MultiWriter(dest, hash), io.LimitReader(src, size+1))
	if counter != nil {
		counter.flush()
	}
	if readErr != nil {
		temp.Close()
		return fmt.Errorf("canvas: 读取权重流失败: %w", readErr)
	}
	if written != size || hex.EncodeToString(hash.Sum(nil)) != sha {
		err = errLocalModelVerify
	} else {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		// 执行节点以另一个 uid 只读挂载同一卷，文件必须全局可读。
		err = os.Chmod(tempPath, 0o644)
	}
	if err != nil {
		if errors.Is(err, errLocalModelVerify) {
			return err
		}
		return fmt.Errorf("%w: %v", errLocalModelStorage, err)
	}
	if err := os.Rename(tempPath, filepath.Join(root, fileName)); err != nil {
		return fmt.Errorf("%w: %v", errLocalModelStorage, err)
	}
	return nil
}

// 下载站自己的 CDN 域名（与桌面 `streamAsset` 的白名单逐条对应）。
var (
	modelScopeCDNHost = regexp.MustCompile(`^cdn-lfs-[a-z]+-\d+\.modelscope\.cn$`)
	modelHubSourceIDs = map[string]bool{"hfMirror": true, "hfMirrorNet": true, "sufy": true, "huggingface": true}
	githubSourceIDs   = map[string]bool{"github": true, "ghfast": true, "ghproxy": true}
	githubCDNHosts    = map[string]bool{
		"github.com":                           true,
		"release-assets.githubusercontent.com": true,
		"raw.githubusercontent.com":            true,
		"media.githubusercontent.com":          true,
	}
)

// allowedDownloadHop 校验下载链上的每一跳：仅 HTTPS、无凭据、无显式端口；
// 除起始源本身外，只允许该下载站自己的 CDN 域名。
func allowedDownloadHop(sourceID string, origin, target *url.URL) bool {
	if target.Scheme != "https" || target.User != nil || target.Port() != "" || target.Hostname() == "" {
		return false
	}
	if target.Scheme == origin.Scheme && target.Host == origin.Host {
		return true
	}
	host := target.Hostname()
	switch {
	case modelHubSourceIDs[sourceID] && (host == "huggingface.co" ||
		strings.HasSuffix(host, ".hf.co") || strings.HasSuffix(host, ".huggingface.co")):
		return true
	case sourceID == "modelScope" && modelScopeCDNHost.MatchString(host):
		return true
	case githubSourceIDs[sourceID] && githubCDNHosts[host]:
		return true
	}
	return false
}

// localModelHTTPClient 不自动跟随跳转（逐跳校验），也不带任何凭据。
func localModelHTTPClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func isRedirectStatus(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// openAssetStream 打开一个白名单源的下载流：逐跳校验跳转，只接受 2xx 且声明体积不超过目录大小。
func openAssetStream(ctx context.Context, client *http.Client, asset localModelAsset, source localModelSource) (io.ReadCloser, error) {
	origin, err := url.Parse(source.URL)
	if err != nil {
		return nil, errLocalModelDownload
	}
	current := origin
	for hop := 0; hop <= localModelMaxRedirects; hop++ {
		if !allowedDownloadHop(source.ID, origin, current) {
			return nil, errLocalModelDownload
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
		if err != nil {
			return nil, errLocalModelDownload
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, errLocalModelDownload
		}
		if isRedirectStatus(resp.StatusCode) {
			location := resp.Header.Get("Location")
			resp.Body.Close()
			next, err := current.Parse(location)
			if err != nil {
				return nil, errLocalModelDownload
			}
			current = next
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 || resp.ContentLength > asset.Size {
			resp.Body.Close()
			return nil, errLocalModelDownload
		}
		return resp.Body, nil
	}
	return nil, errLocalModelDownload
}

// hasLocalModelSource 该资产是否登记了指定下载源。
func hasLocalModelSource(asset localModelAsset, sourceID string) bool {
	for _, source := range asset.Sources {
		if source.ID == sourceID {
			return true
		}
	}
	return false
}

// localModelSourceExists 指定下载源是否在当前平台的目录里登记过（安装请求的参数校验）。
func localModelSourceExists(platform, sourceID string) bool {
	for _, asset := range localModelAssetsFor(platform) {
		if hasLocalModelSource(asset, sourceID) {
			return true
		}
	}
	return false
}

// planLocalModelInstall 排出安装顺序：缺失的依赖在前，主模型在最后（纯函数）。
//
// 已安装的依赖（含被停用的）跳过：不重装、也不改 `enabled`，启停只有一个入口。
// 依赖在当前平台不可安装时返回 errLocalModelUnknown。
func planLocalModelInstall(assets []localModelAsset, installed map[string]bool, targetID string) ([]localModelAsset, error) {
	byID := make(map[string]localModelAsset, len(assets))
	for _, asset := range assets {
		byID[asset.ID] = asset
	}
	target, ok := byID[targetID]
	if !ok {
		return nil, errLocalModelUnknown
	}
	plan := make([]localModelAsset, 0, len(target.Requires)+1)
	for _, dep := range target.Requires {
		asset, ok := byID[dep]
		if !ok {
			return nil, errLocalModelUnknown
		}
		if installed[dep] {
			continue
		}
		plan = append(plan, asset)
	}
	return append(plan, target), nil
}

// cleanupStaleLocalModelTemps 清掉崩溃残留的临时文件（mtime 早于阈值）；正在写入的不动。
func cleanupStaleLocalModelTemps(root string, maxAge time.Duration) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, ".model-") || !strings.HasSuffix(name, ".tmp") {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(root, name))
	}
}

// removeLocalModelTemps 删除属于某个权重的临时文件（卸载时顺带清残留）。
func removeLocalModelTemps(root, fileName string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	prefix := localModelTempPrefix(fileName)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".tmp") {
			continue
		}
		_ = os.Remove(filepath.Join(root, name))
	}
}

// installLocalModelAsset 按目录白名单源安装权重。
//
// 源 id 先校验（不在该资产的源里就直接拒绝，即使文件已在盘上）；已有且校验通过的文件直接复用（幂等）；
// 否则逐个源下载，失败自动换源。返回实际命中的源 id（复用已有文件时为空串）。
// onPhase 回报 downloading / verifying，onProgress 回报当前资产已落盘字节（都可为 nil）。
func installLocalModelAsset(ctx context.Context, client *http.Client, root string, asset localModelAsset, sourceID string, onPhase func(phase string), onProgress func(received int64)) (string, error) {
	sources := asset.Sources
	if sourceID != "" {
		sources = nil
		for _, source := range asset.Sources {
			if source.ID == sourceID {
				sources = append(sources, source)
			}
		}
		if len(sources) == 0 {
			return "", errLocalModelSourceUnknown
		}
	}
	if fileMatches(filepath.Join(root, asset.FileName), asset.Size, asset.SHA256) {
		return "", nil
	}
	// 字节收齐后进入校验（size + sha256 → fsync → 原子改名）；每个源重新从下载阶段开始。
	phase := localModelPhaseDownloading
	var progress func(received int64)
	if onPhase != nil || onProgress != nil {
		progress = func(received int64) {
			if onProgress != nil {
				onProgress(received)
			}
			if onPhase != nil && phase == localModelPhaseDownloading && received >= asset.Size {
				phase = localModelPhaseVerifying
				onPhase(phase)
			}
		}
	}
	for _, source := range sources {
		phase = localModelPhaseDownloading
		if onPhase != nil {
			onPhase(phase)
		}
		body, err := openAssetStream(ctx, client, asset, source)
		if err != nil {
			continue
		}
		err = writeVerified(root, asset.FileName, asset.Size, asset.SHA256, body, progress)
		body.Close()
		if err == nil {
			return source.ID, nil
		}
		if errors.Is(err, errLocalModelStorage) {
			return "", err
		}
	}
	return "", errLocalModelDownload
}

// localModelDependents 返回已安装且依赖 target 的模型 id（纯函数）。
//
// 卸载被依赖的文件会留下「已安装但跑不起来」的模型，所以必须先卸主模型。
func localModelDependents(target string, installed []string, assets []localModelAsset) []string {
	byID := make(map[string]localModelAsset, len(assets))
	for _, asset := range assets {
		byID[asset.ID] = asset
	}
	var out []string
	for _, id := range installed {
		asset, ok := byID[id]
		if !ok || id == target {
			continue
		}
		for _, dep := range asset.Requires {
			if dep == target {
				out = append(out, id)
				break
			}
		}
	}
	return out
}

// localModelVolumePath 取已安装记录的卷内文件名（未安装返回空串）。
func localModelVolumePath(ctx context.Context, appID uint64, modelID string) string {
	var row model.CanvasLocalModel
	if err := db.DB.WithContext(ctx).
		Where("app_id = ? AND model_id = ?", appID, modelID).First(&row).Error; err != nil {
		return ""
	}
	return row.VolumePath
}

// saveLocalModelRecord 写入/更新安装记录；重装只刷新版本与落盘信息，不动 enabled（启停只有一个入口）。
func saveLocalModelRecord(ctx context.Context, appID uint64, asset localModelAsset) error {
	row := model.CanvasLocalModel{
		AppID:       appID,
		ModelID:     asset.ID,
		Version:     asset.Version,
		VolumePath:  asset.FileName,
		Enabled:     true,
		InstalledAt: time.Now(),
	}
	return db.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "app_id"}, {Name: "model_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"version", "volume_path", "installed_at"}),
	}).Create(&row).Error
}

// installedLocalModelIDs 该应用下已安装的模型 id。
func installedLocalModelIDs(ctx context.Context, appID uint64) ([]string, error) {
	var ids []string
	err := db.DB.WithContext(ctx).Model(&model.CanvasLocalModel{}).
		Where("app_id = ?", appID).Order("model_id ASC").Pluck("model_id", &ids).Error
	return ids, err
}

// deleteLocalModelRecord 删除安装记录。
func deleteLocalModelRecord(ctx context.Context, appID uint64, modelID string) error {
	return db.DB.WithContext(ctx).
		Where("app_id = ? AND model_id = ?", appID, modelID).
		Delete(&model.CanvasLocalModel{}).Error
}

// dropUnreferencedLocalModelFile 清掉目录版本变更后不再被任何记录引用的旧文件，避免大文件残留。
func dropUnreferencedLocalModelFile(ctx context.Context, appID uint64, root, fileName string) {
	if !isPlainFileName(fileName) {
		return
	}
	var n int64
	if err := db.DB.WithContext(ctx).Model(&model.CanvasLocalModel{}).
		Where("app_id = ? AND volume_path = ?", appID, fileName).Count(&n).Error; err != nil || n > 0 {
		return
	}
	_ = os.Remove(filepath.Join(root, fileName))
}
