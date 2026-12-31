package model

import "time"

// AudioCaptionTask 是用户级结构化音频标注任务（Qwen-Audio-3.1-Captioner 等）。
//
// 不复用 model.Task/service/task：音频标注结果是一份完整结构化 JSON（可远超 8192 字符），
// 且需要 project_id 可空（桌面本地项目也能提交）、取消不误扣费、结果直接落 result_json。
type AudioCaptionTask struct {
	ID               string  `gorm:"size:26;primaryKey"`
	UserID           uint64  `gorm:"not null;uniqueIndex:uq_audio_caption_user_request"`
	ProjectID        *string `gorm:"size:26;index"`
	ActorUserID      uint64  `gorm:"not null;default:0"`
	RequestID        string  `gorm:"size:64;not null;default:'';uniqueIndex:uq_audio_caption_user_request"`
	ModelEntryID     string  `gorm:"size:128;not null;default:''"`
	ModelID          string  `gorm:"size:64;not null;default:''"`
	UpstreamModel    string  `gorm:"size:128;not null;default:''"`
	FileURL          string  `gorm:"type:text;not null;default:''"`
	SourceDurationMs int64   `gorm:"not null;default:0"`
	Status           string  `gorm:"size:16;not null;default:'queued';index"`
	Progress         *int    `gorm:"column:progress"`
	UpstreamTaskID   string  `gorm:"size:128;not null;default:'';index"`
	ChannelID        uint64  `gorm:"not null;default:0"`
	AdapterID        string  `gorm:"size:64;not null;default:''"`
	ResultJSON       JSON    `gorm:"column:result_json;type:jsonb"`
	BillingRef       string  `gorm:"size:64;not null;default:''"`
	ErrorCode        string  `gorm:"size:64;not null;default:''"`
	ErrorMessage     string  `gorm:"type:text;not null;default:''"`
	PollFailures     int     `gorm:"not null;default:0"`
	// 以下为画布按需句级对齐追加字段（顺序状态机：captioner → 可选 alignment）。
	Phase                   string     `gorm:"size:16;not null;default:'captioner'"`
	AlignmentRequested      bool       `gorm:"not null;default:false"`
	AlignmentMaxSeconds     int        `gorm:"not null;default:0"`
	CaptionResultJSON       JSON       `gorm:"column:caption_result_json;type:jsonb"`
	AlignmentUpstreamTaskID string     `gorm:"size:128;not null;default:'';index"`
	AlignmentStatus         string     `gorm:"size:16;not null;default:'none'"`
	AlignmentPollFailures   int        `gorm:"not null;default:0"`
	AlignmentResultJSON     JSON       `gorm:"column:alignment_result_json;type:jsonb"`
	AlignmentErrorCode      string     `gorm:"size:64;not null;default:''"`
	AlignmentErrorMessage   string     `gorm:"type:text;not null;default:''"`
	LeaseExpiresAt          *time.Time `gorm:"type:timestamptz"`
	DeadlineAt              *time.Time `gorm:"type:timestamptz"`
	StartedAt               *time.Time `gorm:"type:timestamptz"`
	FinishedAt              *time.Time `gorm:"type:timestamptz"`
	CreatedAt               time.Time  `gorm:"type:timestamptz;not null"`
	UpdatedAt               time.Time  `gorm:"type:timestamptz;not null"`
}

func (AudioCaptionTask) TableName() string { return "audio_caption_tasks" }

// 音频标注任务状态（与 canvas 任务状态词表保持一致）。
const (
	AudioCaptionStatusQueued    = "queued"
	AudioCaptionStatusRunning   = "running"
	AudioCaptionStatusSucceeded = "succeeded"
	AudioCaptionStatusFailed    = "failed"
	AudioCaptionStatusCanceled  = "canceled"
)

// 音频标注任务阶段（顺序两阶段）。
const (
	AudioCaptionPhaseCaptioner = "captioner"
	AudioCaptionPhaseAlignment = "alignment"
)

// 音频标注对齐状态。
const (
	AudioCaptionAlignmentNone      = "none"
	AudioCaptionAlignmentQueued    = "queued"
	AudioCaptionAlignmentRunning   = "running"
	AudioCaptionAlignmentSucceeded = "succeeded"
	AudioCaptionAlignmentFailed    = "failed"
	AudioCaptionAlignmentSkipped   = "skipped"
)

// IsAudioCaptionTerminal 判断音频标注任务是否终态。
func IsAudioCaptionTerminal(status string) bool {
	switch status {
	case AudioCaptionStatusSucceeded, AudioCaptionStatusFailed, AudioCaptionStatusCanceled:
		return true
	}
	return false
}
