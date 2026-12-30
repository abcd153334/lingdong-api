package worker

import (
	"context"
	"sync/atomic"
	"time"

	"lingdong-api/internal/service/audiocaption"
)

// AudioCaptionPollJob 轮询专用 audio_caption_tasks 任务并下载/归一化结果。
type AudioCaptionPollJob struct {
	last atomic.Int64
}

func NewAudioCaptionPollJob() *AudioCaptionPollJob { return &AudioCaptionPollJob{} }

func (*AudioCaptionPollJob) Name() string { return "audio_caption_poll" }

func (*AudioCaptionPollJob) Interval() time.Duration { return 2 * time.Second }

func (j *AudioCaptionPollJob) Run(ctx context.Context) error {
	n, err := audiocaption.New(nil).PollOnce(ctx)
	j.last.Store(int64(n))
	return err
}

func (j *AudioCaptionPollJob) LastCount() int { return int(j.last.Load()) }
