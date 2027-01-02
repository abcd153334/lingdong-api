package blobs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func TestProgressReadCloserReportsCumulativeBytes(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 100)
	type sample struct{ done, total int64 }
	var samples []sample
	r := &progressReadCloser{
		r:     bytes.NewReader(payload),
		total: int64(len(payload)),
		onProgress: func(done, total int64) {
			samples = append(samples, sample{done, total})
		},
	}
	buf := make([]byte, 30)
	for {
		_, err := r.Read(buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(samples) == 0 {
		t.Fatal("应回调进度")
	}
	last := samples[len(samples)-1]
	if last.done != int64(len(payload)) || last.total != int64(len(payload)) {
		t.Fatalf("末次进度应为满值: %+v", last)
	}
	for i := 1; i < len(samples); i++ {
		if samples[i].done < samples[i-1].done {
			t.Fatalf("进度不应回退: %+v", samples)
		}
	}
}

func TestCtxCheckReaderStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := ctxCheckReader{ctx: ctx, r: bytes.NewReader([]byte("abc"))}
	if _, err := r.Read(make([]byte, 3)); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应立即返回 context.Canceled，实际 %v", err)
	}
}
