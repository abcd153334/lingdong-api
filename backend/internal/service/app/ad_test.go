package app

import (
	"errors"
	"strings"
	"testing"

	"lingdong-api/internal/pkg/errs"
)

func topAd() AdInput {
	return AdInput{
		Slot: "home_top_banner", Title: "顶部活动", ImageIcon: "upload:01j9z3k4m5n6p7q8r9s0t1v2w3",
		ImageWidth: 1920, ImageHeight: 300, LinkType: "external", LinkURL: "https://example.com/campaign",
		OpenMode: "new", Platforms: "all",
	}
}

func cardAd() AdInput {
	return AdInput{
		Slot: "home_create_cards", Title: "卡片活动", ImageIcon: "upload:01j9z3k4m5n6p7q8r9s0t1v2w3",
		ImageWidth: 320, ImageHeight: 600, LinkType: "external", LinkURL: "https://example.com/card",
		OpenMode: "new", Platforms: "all",
	}
}

func TestNormalizeAdDefaultsAndTrim(t *testing.T) {
	in, msg := NormalizeAd(AdInput{
		Slot: " Home_Top_Banner ", Title: "  活动  ", ImageIcon: " upload:01j9z3k4m5n6p7q8r9s0t1v2w3 ",
		Platforms: " ALL ",
	})
	if msg != "" {
		t.Fatalf("合法最小输入应通过，实际 %q", msg)
	}
	if in.Slot != "home_top_banner" || in.Title != "活动" || in.Platforms != "all" {
		t.Fatalf("未做归一: %+v", in)
	}
	if in.LinkType != "none" || in.LinkURL != "" || in.OpenMode != "new" {
		t.Fatalf("缺省链接类型应归一为 none/new，实际 %+v", in)
	}
}

func TestNormalizeAdRejectsInvalidFields(t *testing.T) {
	cases := []struct {
		name string
		edit func(*AdInput)
		want string
	}{
		{"广告位非法", func(in *AdInput) { in.Slot = "home_side" }, "广告位不合法"},
		{"标题缺失", func(in *AdInput) { in.Title = "   " }, "广告标题必填"},
		{"标题超长", func(in *AdInput) { in.Title = strings.Repeat("字", 101) }, "广告标题不超过 100 个字符"},
		{"缺图片", func(in *AdInput) { in.ImageIcon = " " }, "请上传广告图片"},
		{"平台非法", func(in *AdInput) { in.Platforms = "mobile" }, "目标平台只能是 all / web / desktop"},
		{"链接类型非法", func(in *AdInput) { in.LinkType = "iframe" }, "链接类型只能是 none / external / internal"},
		{"打开方式非法", func(in *AdInput) { in.OpenMode = "popup" }, "打开方式只能是 new / same"},
	}
	for _, c := range cases {
		in := topAd()
		c.edit(&in)
		if _, msg := NormalizeAd(in); msg != c.want {
			t.Errorf("%s: msg=%q，期望 %q", c.name, msg, c.want)
		}
	}
	for _, sort := range []int{-1, 10000} {
		in := cardAd()
		in.SortOrder = sort
		if _, msg := NormalizeAd(in); msg != "排序值需在 0–9999 之间" {
			t.Errorf("排序 %d 应拒绝，实际 %q", sort, msg)
		}
	}
}

func TestNormalizeAdAcceptsAnyImageDimensions(t *testing.T) {
	// 广告图片比例与尺寸由管理员自行决定：服务端不校验、不拒绝、不归一。
	cases := []struct {
		name string
		slot string
		w, h int
	}{
		{"顶部通栏极端竖图", "home_top_banner", 100, 1200},
		{"顶部通栏极端横图", "home_top_banner", 9000, 1},
		{"顶部通栏正方形", "home_top_banner", 100, 100},
		{"顶部通栏未知宽高", "home_top_banner", 0, 0},
		{"卡片位仅宽", "home_create_cards", 300, 0},
		{"卡片位超大尺寸", "home_create_cards", 5000, 100},
	}
	for _, c := range cases {
		in := topAd()
		in.Slot, in.ImageWidth, in.ImageHeight = c.slot, c.w, c.h
		got, msg := NormalizeAd(in)
		if msg != "" {
			t.Errorf("%s 应通过，实际 %q", c.name, msg)
		}
		if got.ImageWidth != c.w || got.ImageHeight != c.h {
			t.Errorf("%s 宽高应原样保留，实际 %dx%d", c.name, got.ImageWidth, got.ImageHeight)
		}
	}
}

func TestNormalizeAdLinks(t *testing.T) {
	ext := func(raw string) AdInput {
		in := cardAd()
		in.LinkType, in.LinkURL = "external", raw
		return in
	}
	for _, raw := range []string{"https://example.com/a?x=1", "http://example.com"} {
		if _, msg := NormalizeAd(ext(raw)); msg != "" {
			t.Errorf("外链 %q 应通过，实际 %q", raw, msg)
		}
	}
	for _, raw := range []string{
		"", "ftp://example.com", "javascript:alert(1)", "https://user:pass@example.com",
		"https://example.com/" + strings.Repeat("a", 1025), "/home", "example.com",
	} {
		if _, msg := NormalizeAd(ext(raw)); !strings.Contains(msg, "外部链接必须是 http(s)") {
			t.Errorf("外链 %q 应拒绝，实际 %q", raw, msg)
		}
	}

	intern := func(raw string) AdInput {
		in := cardAd()
		in.LinkType, in.LinkURL = "internal", raw
		return in
	}
	for _, raw := range []string{"/home", "/inspiration?tab=hot", "/media-library?type=image"} {
		if _, msg := NormalizeAd(intern(raw)); msg != "" {
			t.Errorf("内链 %q 应通过，实际 %q", raw, msg)
		}
	}
	for _, raw := range []string{
		"", "/", "/settings", "//evil.com/home", "/home#top", `/home\evil`, "/home x", "/ho\nme", "https://example.com/home",
	} {
		if _, msg := NormalizeAd(intern(raw)); !strings.Contains(msg, "站内链接只支持") {
			t.Errorf("内链 %q 应拒绝，实际 %q", raw, msg)
		}
	}

	// link_type=none 时清空历史链接并强制 new。
	in := cardAd()
	in.LinkType, in.LinkURL, in.OpenMode = "none", "https://example.com", "same"
	got, msg := NormalizeAd(in)
	if msg != "" {
		t.Fatalf("none 应通过，实际 %q", msg)
	}
	if got.LinkURL != "" || got.OpenMode != "new" {
		t.Fatalf("none 必须清空链接并归一 new，实际 %+v", got)
	}
}

func TestPlatformMaskAndOverlap(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"all", "web", true},
		{"all", "desktop", true},
		{"web", "desktop", false},
		{"web", "web", true},
		{"desktop", "all", true},
		{"unknown", "all", false},
	}
	for _, c := range cases {
		if got := PlatformsOverlap(c.a, c.b); got != c.want {
			t.Errorf("PlatformsOverlap(%q,%q)=%v，期望 %v", c.a, c.b, got, c.want)
		}
	}
}

func TestDefOrMapsAdErrors(t *testing.T) {
	if def := DefOr(ErrAdNotFound, errs.Internal); def.Code != errs.AppAdNotFound.Code {
		t.Fatalf("ErrAdNotFound 应映射为 %s，实际 %s", errs.AppAdNotFound.Code, def.Code)
	}
	def := DefOr(&AdInputError{Message: "广告标题必填"}, errs.Internal)
	if def.Code != errs.InvalidParam.Code || def.Message != "广告标题必填" {
		t.Fatalf("AdInputError 应映射为 invalid_param + 文案，实际 %+v", def)
	}
	if def := DefOr(errors.New("boom"), errs.Internal); def.Code != errs.Internal.Code {
		t.Fatalf("未知错误应回落到 fallback，实际 %s", def.Code)
	}
}
