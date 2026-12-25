package canvasapi

import (
	"bytes"
	"encoding/json"
	"path"
	"strings"
)

// 作品项目包规范 v2（与 packages/shared/src/works/package-format.ts 对齐）：
//
//	works-package.json  清单（仅 canvas 文件条目）
//	project.json        项目元数据
//	canvas/**           工作区内容（工作区相对路径加 canvas/ 前缀）
const (
	workPackageFormatVersion = 2
	workPackageManifestName  = "works-package.json"
	workPackageProjectName   = "project.json"
	workPackageCanvasPrefix  = "canvas/"
)

type workPackageFileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Method string `json:"method"`
}

type workPackageManifest struct {
	FormatVersion int                    `json:"formatVersion"`
	FileCount     int                    `json:"fileCount"`
	TotalBytes    int64                  `json:"totalBytes"`
	Files         []workPackageFileEntry `json:"files"`
}

var worksReservedWindowsNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

var worksCompressedExts = map[string]bool{
	"png": true, "jpg": true, "jpeg": true, "webp": true, "gif": true, "bmp": true, "avif": true, "heic": true, "ico": true,
	"mp4": true, "webm": true, "mov": true, "mkv": true, "avi": true, "m4v": true,
	"mp3": true, "m4a": true, "aac": true, "ogg": true, "oga": true, "flac": true, "opus": true, "wav": true,
	"glb": true, "zip": true, "gz": true, "tgz": true, "rar": true, "7z": true, "woff": true, "woff2": true,
	"ktx2": true, "hdr": true, "exr": true, "psd": true,
}

var worksExcludedWorkspaceDirs = map[string]bool{
	".agent": true, ".preview": true, ".works-upload": true, ".git": true,
	"node_modules": true, "logs": true, "tmp": true, ".cache": true,
}

var worksExcludedFileSuffixes = []string{".log", ".bak", ".orig", ".rej", ".tmp"}

var worksProjectRootArtifactDirs = map[string]bool{
	"thumbs": true, "llm-chat": true, "media-queue": true, ".backups": true, "logs": true,
	"tmp": true, "node_modules": true, ".git": true, ".cache": true, ".works-upload": true,
	".agent": true, ".preview": true,
}

// normalizeWorkPackagePath 归一化并校验包/工作区相对路径（拒绝穿越/盘符/非法字符/尾点/保留名）。
func normalizeWorkPackagePath(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	value := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if value == "" || len(value) > 1024 {
		return "", false
	}
	if strings.HasPrefix(value, "/") || (len(value) >= 2 && value[1] == ':') {
		return "", false
	}
	segments := strings.Split(value, "/")
	clean := make([]string, 0, len(segments))
	for _, seg := range segments {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", false
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return "", false
			}
		}
		if strings.ContainsAny(seg, `<>:"|?*`) {
			return "", false
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return "", false
		}
		base := strings.SplitN(seg, ".", 2)[0]
		if worksReservedWindowsNames[strings.ToLower(base)] {
			return "", false
		}
		clean = append(clean, seg)
	}
	if len(clean) == 0 {
		return "", false
	}
	return strings.Join(clean, "/"), true
}

func isExcludedWorkspaceRelPath(rel string) bool {
	clean, ok := normalizeWorkPackagePath(rel)
	if !ok {
		return true
	}
	lowerSegs := strings.Split(strings.ToLower(clean), "/")
	for _, seg := range lowerSegs {
		if worksExcludedWorkspaceDirs[seg] || strings.HasPrefix(seg, ".lingdongcopy") {
			return true
		}
	}
	name := lowerSegs[len(lowerSegs)-1]
	if name == "thumbs.db" || name == ".ds_store" {
		return true
	}
	if strings.HasPrefix(name, "auth") && strings.HasSuffix(name, ".json") {
		return true
	}
	if strings.Contains(name, ".session") {
		return true
	}
	for _, suffix := range worksExcludedFileSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func isProjectRootArtifactName(name string) bool {
	lower := strings.ToLower(strings.ReplaceAll(name, "\\", "/"))
	if worksProjectRootArtifactDirs[lower] {
		return true
	}
	return strings.HasSuffix(lower, ".bak") || lower == "thumbs.db" || lower == ".ds_store"
}

func workPackageCompressionMethod(rel string) string {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(rel), "."))
	if worksCompressedExts[ext] {
		return "store"
	}
	return "deflate"
}

func canonicalWorkPackagePath(workspaceRel string) (string, bool) {
	clean, ok := normalizeWorkPackagePath(workspaceRel)
	if !ok || isExcludedWorkspaceRelPath(clean) {
		return "", false
	}
	return workPackageCanvasPrefix + clean, true
}

func workspacePathFromWorkPackage(pkgPath string) (string, bool) {
	clean, ok := normalizeWorkPackagePath(pkgPath)
	if !ok || !strings.HasPrefix(clean, workPackageCanvasPrefix) {
		return "", false
	}
	rel := strings.TrimPrefix(clean, workPackageCanvasPrefix)
	if rel == "" || isExcludedWorkspaceRelPath(rel) {
		return "", false
	}
	return rel, true
}

// workPackageLayout 判定包内工作区布局：
// v2（含清单）、flat（旧服务端平铺）、prefixed（旧桌面 canvas/ 前缀）、unknown。
func workPackageLayout(entries []string) string {
	hasManifest := false
	hasPrefixed := false
	hasFlatSignal := false
	for _, raw := range entries {
		name := strings.ReplaceAll(strings.ReplaceAll(raw, "\\", "/"), "\x00", "")
		name = strings.TrimPrefix(name, "/")
		if name == "" || strings.HasSuffix(name, "/") {
			continue
		}
		if name == workPackageManifestName {
			hasManifest = true
			continue
		}
		if hasManifest {
			continue
		}
		if name == workPackageProjectName {
			continue
		}
		segs := strings.Split(name, "/")
		top := strings.ToLower(segs[0])
		if worksProjectRootArtifactDirs[top] {
			continue
		}
		if strings.HasPrefix(name, workPackageCanvasPrefix) {
			hasPrefixed = true
			continue
		}
		if top == "assets" {
			hasFlatSignal = true
			continue
		}
		if strings.HasSuffix(strings.ToLower(name), ".json") {
			hasFlatSignal = true
		}
	}
	if hasManifest {
		return "v2"
	}
	if hasFlatSignal {
		return "flat"
	}
	if hasPrefixed {
		return "prefixed"
	}
	return "unknown"
}

func parseWorkPackageManifestBytes(raw []byte) (*workPackageManifest, error) {
	var m workPackageManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, workImportInvalid("项目包清单不是合法 JSON")
	}
	if m.FormatVersion != workPackageFormatVersion {
		return nil, workImportInvalid("项目包清单版本不支持")
	}
	var total int64
	seen := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		clean, ok := normalizeWorkPackagePath(f.Path)
		if !ok || clean != f.Path || !strings.HasPrefix(clean, workPackageCanvasPrefix) {
			return nil, workImportInvalid("项目包清单包含非法路径")
		}
		if _, ok := workspacePathFromWorkPackage(clean); !ok {
			return nil, workImportInvalid("项目包清单包含非法路径")
		}
		if seen[clean] {
			return nil, workImportInvalid("项目包清单包含重复路径")
		}
		seen[clean] = true
		if f.Size < 0 || (f.Method != "store" && f.Method != "deflate") {
			return nil, workImportInvalid("项目包清单条目无效")
		}
		total += f.Size
	}
	if m.FileCount != len(m.Files) || m.TotalBytes != total {
		return nil, workImportInvalid("项目包清单统计不一致")
	}
	return &m, nil
}
