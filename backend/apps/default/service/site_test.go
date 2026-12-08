package service

import (
	"fmt"
	"testing"

	dm "lingdong-api/apps/default/model"
)

func TestNormalizeValidSite(t *testing.T) {
	in := SettingsInput{
		Enabled: true,
		SEO:     SEOInput{Title: "标题"},
		Gallery: []GalleryInput{{
			VideoURL: "asset:0123456789abcdefghijklmnop",
			Alt:      "作品",
		}},
		Tutorials: []TutorialInput{{Title: "教程", Kind: "link", URL: "https://example.com/doc"}},
		NavLinks:  []NavLinkInput{{Label: "文档", Href: "https://example.com"}},
		Images:    []ImageInput{{SlotKey: "home.hero", URL: "asset:0123456789abcdefghijklmnop"}},
		Filing:    FilingInput{ICP: "皖ICP备00000000号-1", Police: "皖公网安备34010402705194号"},
	}
	got, err := Normalize(in)
	if err != nil {
		t.Fatalf("Normalize 不应失败: %v", err)
	}
	if got.Gallery[0].Sort != 0 || got.Tutorials[0].Sort != 0 || got.NavLinks[0].Sort != 0 {
		t.Fatalf("列表 sort 应按提交顺序归一: %+v", got)
	}
}

func TestNormalizeRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		in   SettingsInput
	}{
		{"下载地址不是 http", SettingsInput{DownloadMacURL: "ftp://x"}},
		{"媒体地址不是 asset/http", SettingsInput{FaviconURL: "/v1/media/old"}},
		{"作品为空壳", SettingsInput{Gallery: []GalleryInput{{Alt: "x"}}}},
		{"导航文案过长", SettingsInput{NavLinks: []NavLinkInput{{Label: "超过十个字符的导航文案", Href: "https://x.com"}}}},
		{"ICP 备案无数字", SettingsInput{Filing: FilingInput{ICP: "sdfds"}}},
		{"公安备案无数字", SettingsInput{Filing: FilingInput{Police: "sdfds"}}},
		{"图位重复", SettingsInput{Images: []ImageInput{
			{SlotKey: "home.hero", URL: "https://x.com/a.png"},
			{SlotKey: "home.hero", URL: "https://x.com/b.png"},
		}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Normalize(c.in); err == nil {
				t.Fatal("应返回校验错误")
			}
		})
	}
}

func TestNormalizeAcceptsAllImageSlots(t *testing.T) {
	images := make([]ImageInput, MaxImages)
	for i := range images {
		images[i] = ImageInput{
			SlotKey: fmt.Sprintf("home.slot.%02d", i),
			URL:     "https://example.com/a.png",
		}
	}
	if _, err := Normalize(SettingsInput{Images: images}); err != nil {
		t.Fatalf("应允许提交全部 %d 个图位: %v", MaxImages, err)
	}
}

func TestNormalizeClearsUnchangedLegacyFiling(t *testing.T) {
	got, err := normalizeSiteSettings(
		SettingsInput{Filing: FilingInput{ICP: "sdfds", Police: "sdfds"}},
		dm.SiteSettings{ICPNumber: "sdfds", PoliceNumber: "sdfds"},
	)
	if err != nil {
		t.Fatalf("未修改的历史脏备案号不应阻断保存: %v", err)
	}
	if got.Filing.ICP != "" || got.Filing.Police != "" {
		t.Fatalf("历史脏备案号应在落库时清空: %+v", got.Filing)
	}
}

func TestNormalizeCapsLists(t *testing.T) {
	gallery := make([]GalleryInput, MaxGalleryItems+1)
	for i := range gallery {
		gallery[i] = GalleryInput{ImageURL: "https://example.com/a.png"}
	}
	if _, err := Normalize(SettingsInput{Gallery: gallery}); err == nil {
		t.Fatal("超出作品上限应失败")
	}
}
