// Package storageusage 是用户长期存储用量与配额校验的唯一实现。
//
// 口径（全仓唯一公式）：
//
//	billable_used_bytes = longterm_files 活跃字节（expires_at > now）
//	                    + 用户名下项目的去重 live billable blob 字节（排除 .agent/.preview/project.json）
//	                    + 用户名下项目待绑定上传字节（project_upload_pending，与 live 去重）
//	quota_bytes         = 分组 storage_mb << 20
//
// 不在本包之外复制统计口径：upload、blobs、canvasapi、worker 与管理台一律委托这里。
// 本包不 import collab/blobs（blobs 反向依赖本包做写后校验），路径分类由调用方传入。
package storageusage

import (
	"errors"
	"fmt"
)

// 用量状态（前端按此渲染禁用态/警示态）。
const (
	StateOK       = "ok"
	StateFull     = "full"
	StateOver     = "over"
	StateDisabled = "disabled"
)

// ErrStorageDisabled 表示当前分组未分配云端存储（storage_mb=0 或分组不存在）。
var ErrStorageDisabled = errors.New("storageusage: 当前套餐未开通云端存储")

// ErrQuotaExceeded 是配额不足的哨兵错误；具体数值由 *QuotaError 携带。
var ErrQuotaExceeded = errors.New("storageusage: 云端存储空间不足")

// QuotaError 携带生成动态文案所需的数值（已用/配额/本次需要/超出）。
type QuotaError struct {
	Used  int64
	Quota int64
	Need  int64
	Over  int64
}

func (e *QuotaError) Error() string { return ErrQuotaExceeded.Error() }

// Is 让 errors.Is(err, ErrQuotaExceeded) 成立。
func (e *QuotaError) Is(target error) bool { return target == ErrQuotaExceeded }

// UsageSnapshot 是用户存储用量的完整派生快照（唯一对外形状）。
type UsageSnapshot struct {
	Enabled        bool   `json:"enabled"`
	Group          string `json:"group"`
	QuotaMB        int64  `json:"quota_mb"`
	RetentionDays  int64  `json:"retention_days"`
	State          string `json:"state"`
	UsedBytes      int64  `json:"used_bytes"`
	RemainingBytes int64  `json:"remaining_bytes"`
	OverBytes      int64  `json:"over_bytes"`
	// FileCount 是活跃长期文件数（兼容旧接口字段）。
	FileCount int64         `json:"file_count"`
	LongTerm  LongTermUsage `json:"longterm"`
	Projects  ProjectUsage  `json:"projects"`
	Temp      TempUsage     `json:"temp"`
}

// LongTermUsage 是长期存储按来源分组的用量。
type LongTermUsage struct {
	UsedBytes           int64 `json:"used_bytes"`
	FileCount           int64 `json:"file_count"`
	MediaLibraryBytes   int64 `json:"media_library_bytes"`
	MediaLibraryCount   int64 `json:"media_library_count"`
	ChatAttachmentBytes int64 `json:"chat_attachment_bytes"`
	ChatAttachmentCount int64 `json:"chat_attachment_count"`
	OpenAPIBytes        int64 `json:"openapi_bytes"`
	OpenAPICount        int64 `json:"openapi_count"`
	ExpiredPendingBytes int64 `json:"expired_pending_bytes"`
}

// ProjectUsage 是云端项目工作区占用（按 owner 归集、按 blob 去重）。
type ProjectUsage struct {
	UsedBytes     int64 `json:"used_bytes"`
	BillableBytes int64 `json:"billable_bytes"`
	// PendingBytes 是已上传/上传中但尚未绑定路径或聊天引用的待绑定占用（计入顶层 used_bytes）。
	PendingBytes  int64 `json:"pending_bytes"`
	InternalBytes int64 `json:"internal_bytes"`
	DocumentBytes int64 `json:"document_bytes"`
	ProjectCount  int64 `json:"project_count"`
	BlobCount     int64 `json:"blob_count"`
}

// TempUsage 是临时区占用（临时上传与任务产物，不占长期配额，仅供界面分区展示）。
type TempUsage struct {
	UploadsBytes   int64 `json:"uploads_bytes"`
	UploadsCount   int64 `json:"uploads_count"`
	ArtifactsBytes int64 `json:"artifacts_bytes"`
	ArtifactsCount int64 `json:"artifacts_count"`
}

// StateOf 按唯一状态机计算状态：disabled 优先，其次 over/full/ok。
func StateOf(enabled bool, used, quota int64) string {
	if !enabled {
		return StateDisabled
	}
	if used > quota {
		return StateOver
	}
	if used >= quota {
		return StateFull
	}
	return StateOK
}

// FormatQuotaMessage 生成配额相关错误的唯一动态 L1 文案（服务端唯一来源，客户端直接展示）。
func FormatQuotaMessage(err error, need int64) string {
	if errors.Is(err, ErrStorageDisabled) {
		return "当前套餐未开通云端存储"
	}
	if errors.Is(err, ErrQuotaExceeded) {
		var qe *QuotaError
		if errors.As(err, &qe) {
			if need <= 0 {
				need = qe.Need
			}
			used := formatBytes(qe.Used)
			quota := formatBytes(qe.Quota)
			if qe.Over > 0 {
				return fmt.Sprintf("云端存储空间不足：已用 %s / %s，已超出套餐容量 %s，清理后可继续上传或生成",
					used, quota, formatBytes(qe.Over))
			}
			if need > 0 {
				return fmt.Sprintf("云端存储空间不足：已用 %s / %s，本次需要 %s。请删除不需要的项目或素材后重试",
					used, quota, formatBytes(need))
			}
			return fmt.Sprintf("云端存储空间不足：已用 %s / %s。请删除不需要的项目或素材后重试", used, quota)
		}
		return ErrQuotaExceeded.Error()
	}
	return "云端存储空间不足，请清理不需要的项目或素材后重试"
}

func formatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	div := int64(unit)
	idx := 0
	for n >= div*unit && idx < len(units)-1 {
		div *= unit
		idx++
	}
	val := float64(n) / float64(div)
	if val >= 100 || val == float64(int64(val)) {
		return fmt.Sprintf("%.0f %s", val, units[idx])
	}
	return fmt.Sprintf("%.1f %s", val, units[idx])
}

func overOf(used, quota int64) int64 {
	if used > quota {
		return used - quota
	}
	return 0
}
