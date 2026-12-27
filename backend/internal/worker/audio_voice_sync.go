package worker

import (
	"context"
	"time"

	"lingdong-api/internal/service/voice"
)

const audioVoiceSyncInterval = 30 * time.Second

// AudioVoiceSyncJob 同步处理中音色的上游状态，并重试 deleting 音色的上游删除。
type AudioVoiceSyncJob struct{}

// NewAudioVoiceSyncJob 构造音色状态同步任务。
func NewAudioVoiceSyncJob() *AudioVoiceSyncJob { return &AudioVoiceSyncJob{} }

// Name 返回任务标识。
func (*AudioVoiceSyncJob) Name() string { return "audio_voice_sync" }

// Interval 返回执行节拍。
func (*AudioVoiceSyncJob) Interval() time.Duration { return audioVoiceSyncInterval }

// Run 执行一轮同步与删除重试。
func (*AudioVoiceSyncJob) Run(ctx context.Context) error {
	if _, err := voice.SyncPending(ctx); err != nil {
		return err
	}
	if _, err := voice.RetryDeleting(ctx); err != nil {
		return err
	}
	return nil
}
