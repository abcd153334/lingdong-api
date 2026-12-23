package canvasapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestArchiveEntryName(t *testing.T) {
	used := map[string]struct{}{}
	cases := []struct {
		raw  string
		want string
	}{
		{"photo.png", "photo.png"},
		{"../../etc/passwd", "passwd"},
		{`C:\dir\clip.mp4`, "clip.mp4"},
		{"", "file"},
		{"photo.png", "photo (2).png"},
		{"photo.png", "photo (3).png"},
	}
	for _, c := range cases {
		if got := archiveEntryName(c.raw, used); got != c.want {
			t.Fatalf("archiveEntryName(%q) = %q，期望 %q", c.raw, got, c.want)
		}
	}
}

func TestParseMediaArchiveIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	parse := func(rawQuery string) ([]string, int) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/media-library/archive?"+rawQuery, nil)
		ids, _ := parseMediaArchiveIDs(c)
		return ids, w.Code
	}

	ids, code := parse("ids=a,b&ids=b,c")
	if code == http.StatusBadRequest {
		t.Fatal("合法 ids 不应返回 400")
	}
	if strings.Join(ids, ",") != "a,b,c" {
		t.Fatalf("ids 去重/保序错误：%v", ids)
	}

	if _, code := parse(""); code != http.StatusBadRequest {
		t.Fatalf("空 ids 应返回 400，实际 %d", code)
	}
	tooMany := make([]string, 0, mediaArchiveMaxItems+1)
	for i := 0; i <= mediaArchiveMaxItems; i++ {
		tooMany = append(tooMany, fmt.Sprintf("id%d", i))
	}
	if _, code := parse("ids=" + strings.Join(tooMany, ",")); code != http.StatusBadRequest {
		t.Fatalf("超上限 ids 应返回 400，实际 %d", code)
	}
}
