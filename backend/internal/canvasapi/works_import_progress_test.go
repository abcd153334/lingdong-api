package canvasapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestWorkImportProgressConcurrentMonotonic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/canvas/works/x/import", nil)
	sse := startWorksSSE(c)
	defer sse.close()
	p := &workImportProgress{sse: sse}

	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(base int) {
			defer wg.Done()
			for i := 1; i <= 20; i++ {
				done := int64(base*20 + i)
				percent := 10 + int(done*80/80)
				if percent > 90 {
					percent = 90
				}
				p.emit("importing", percent, done, 80, 0, 4)
			}
		}(worker)
	}
	wg.Wait()

	body := rec.Body.String()
	lastPct := -1
	count := 0
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var msg struct {
			Type    string `json:"type"`
			Percent int    `json:"percent"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &msg); err != nil {
			continue
		}
		if msg.Type != "progress" {
			continue
		}
		count++
		if msg.Percent < lastPct {
			t.Fatalf("SSE 进度回退: last=%d cur=%d body=%s", lastPct, msg.Percent, body)
		}
		lastPct = msg.Percent
	}
	if count == 0 {
		t.Fatal("应至少发送一条进度事件")
	}
}
