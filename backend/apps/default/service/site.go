package service

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	coremodel "lingdong-api/internal/model"
	"lingdong-api/internal/service/app"
	"lingdong-api/internal/service/iconref"
)

// 列表上限。与旧官网契约保持一致，保存时统一校验。
const (
	MaxGalleryItems = 12
	MaxTutorials    = 20
	MaxNavLinks     = 4
	MaxImages       = 13
	MaxTutorialName = 80
	MaxNavLabel     = 10
	MaxImageAlt     = 200
)

// GalleryInput / TutorialInput / NavLinkInput / ImageInput 是管理端提交的行。
type GalleryInput struct {
	VideoURL   string `json:"video_url"`
	ImageURL   string `json:"image_url"`
	PosterAuto bool   `json:"poster_auto"`
	Alt        string `json:"alt"`
	Sort       int    `json:"sort"`
}

type TutorialInput struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	Kind      string `json:"kind"`
	PosterURL string `json:"poster_url"`
	Sort      int    `json:"sort"`
}

type NavLinkInput struct {
	Label string `json:"label"`
	Href  string `json:"href"`
	Sort  int    `json:"sort"`
}

type ImageInput struct {
	SlotKey string `json:"slot_key"`
	URL     string `json:"url"`
	Alt     string `json:"alt"`
}

// SettingsInput 是官网配置的全量写入体（品牌字段不在这里，来自 apps 表）。
type HeroInput struct {
	VideoURL       string `json:"video_url"`
	VideoPosterURL string `json:"video_poster_url"`
	ImageURL       string `json:"image_url"`
	PreviewURL     string `json:"preview_url"`
}

type DemoInput struct {
	VideoURL       string `json:"video_url"`
	VideoPosterURL string `json:"video_poster_url"`
}

type SEOInput struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	OGImageURL  string `json:"og_image_url"`
}

type ContactInput struct {
	QQGroup   string `json:"qq_group"`
	QQSupport string `json:"qq_support"`
	QRURL     string `json:"qr_url"`
}

type FilingInput struct {
	ICP    string `json:"icp"`
	Police string `json:"police"`
}

// SettingsInput 与管理端 PUT 的嵌套 JSON 一一对应。
type SettingsInput struct {
	Enabled bool `json:"enabled"`

	FaviconURL string    `json:"favicon_url"`
	Hero       HeroInput `json:"hero"`
	Demo       DemoInput `json:"demo"`

	DownloadWindowsURL string `json:"download_windows_url"`
	DownloadMacURL     string `json:"download_mac_url"`

	SEO     SEOInput     `json:"seo"`
	Contact ContactInput `json:"contact"`
	Filing  FilingInput  `json:"filing"`

	Gallery   []GalleryInput  `json:"gallery"`
	Tutorials []TutorialInput `json:"tutorials"`
	NavLinks  []NavLinkInput  `json:"nav_links"`
	Images    []ImageInput    `json:"images"`
}

// ValidationError 是字段级校验错误；controller 直接把它转成 invalid_param 的文案。
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

func invalid(field, msg string) error { return &ValidationError{Field: field, Message: msg} }

// hasFilingDigits 要求备案号至少包含 6 位连续数字；纯文字/占位内容不能入库，
// 否则官网页脚会生成无效的备案查询链接。
func hasFilingDigits(s string) bool {
	run := 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			run++
			if run >= 6 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

// AdminView 是管理端 GET 的返回体。
type AdminView struct {
	AppID   uint64 `json:"app_id"`
	Slug    string `json:"slug"`
	Enabled bool   `json:"enabled"`

	Brand BrandView `json:"brand"`

	FaviconURL string `json:"favicon_url"`

	Hero HeroView `json:"hero"`
	Demo DemoView `json:"demo"`

	Gallery   []GalleryView  `json:"gallery"`
	Tutorials []TutorialView `json:"tutorials"`
	NavLinks  []NavLinkView  `json:"nav_links"`

	Download DownloadView `json:"download"`
	SEO      SEOView      `json:"seo"`
	Contact  ContactView  `json:"contact"`
	Filing   FilingView   `json:"filing"`
	Images   []ImageView  `json:"images"`

	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

type BrandView struct {
	Name         string `json:"name"`
	Tagline      string `json:"tagline"`
	Description  string `json:"description"`
	LogoURL      string `json:"logo_url"`
	ContactEmail string `json:"contact_email"`
}

type HeroView struct {
	VideoURL       string `json:"video_url"`
	VideoPosterURL string `json:"video_poster_url"`
	ImageURL       string `json:"image_url"`
	PreviewURL     string `json:"preview_url"`
}

type DemoView struct {
	VideoURL       string `json:"video_url"`
	VideoPosterURL string `json:"video_poster_url"`
}

type GalleryView struct {
	VideoURL   string `json:"video_url"`
	ImageURL   string `json:"image_url"`
	PosterAuto bool   `json:"poster_auto"`
	Alt        string `json:"alt"`
	Sort       int    `json:"sort"`
}

type TutorialView struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	Kind      string `json:"kind"`
	PosterURL string `json:"poster_url"`
	Sort      int    `json:"sort"`
}

type NavLinkView struct {
	Label string `json:"label"`
	Href  string `json:"href"`
	Sort  int    `json:"sort"`
}

type ImageView struct {
	SlotKey string `json:"slot_key"`
	URL     string `json:"url"`
	Alt     string `json:"alt"`
}

type DownloadView struct {
	WindowsURL          string `json:"windows_url"`
	WindowsURLEffective string `json:"windows_url_effective"`
	MacURL              string `json:"mac_url"`
	Version             string `json:"version"`
	ReleaseNotes        string `json:"release_notes"`
}

type SEOView struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	OGImageURL  string `json:"og_image_url"`
}

type ContactView struct {
	QQGroup   string `json:"qq_group"`
	QQSupport string `json:"qq_support"`
	QRURL     string `json:"qr_url"`
}

type FilingView struct {
	ICP    string `json:"icp"`
	Police string `json:"police"`
}

// SiteView 是公开 GET /api/apps/:slug/site 的返回体（camelCase 兼容旧官网）。
type SiteView struct {
	Enabled bool `json:"enabled"`

	Brand PublicBrandView `json:"brand"`

	Hero     PublicHeroView         `json:"hero"`
	Demo     PublicDemoView         `json:"demo"`
	Gallery  []PublicGallery        `json:"gallery"`
	Tutorial []PublicTutorial       `json:"tutorials"`
	NavLinks []PublicNavLink        `json:"navLinks"`
	Download PublicDownload         `json:"download"`
	SEO      PublicSEO              `json:"seo"`
	Contact  PublicContact          `json:"contact"`
	Filing   FilingView             `json:"filing"`
	Images   map[string]PublicImage `json:"images"`
}

type PublicBrandView struct {
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	Description string `json:"description"`
	LogoURL     string `json:"logoUrl"`
	FaviconURL  string `json:"faviconUrl"`
}

type PublicHeroView struct {
	Media      PublicHeroMedia `json:"media"`
	PreviewURL string          `json:"previewUrl"`
	ImageURL   string          `json:"imageUrl"`
	VideoURL   string          `json:"videoUrl"`
}

type PublicHeroMedia struct {
	PreviewURL     string `json:"previewUrl"`
	ImageURL       string `json:"imageUrl"`
	VideoURL       string `json:"videoUrl"`
	VideoPosterURL string `json:"videoPosterUrl"`
}

type PublicDemoView struct {
	VideoURL  string `json:"videoUrl"`
	PosterURL string `json:"posterUrl"`
}

type PublicGallery struct {
	VideoURL string `json:"videoUrl"`
	ImageURL string `json:"imageUrl"`
	Alt      string `json:"alt"`
}

type PublicTutorial struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	Kind      string `json:"kind"`
	PosterURL string `json:"posterUrl,omitempty"`
}

type PublicNavLink struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

type PublicDownload struct {
	WindowsURL   string `json:"windowsUrl"`
	MacURL       string `json:"macUrl"`
	Version      string `json:"version"`
	ReleaseNotes string `json:"releaseNotes"`
}

type PublicSEO struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	OGImageURL  string `json:"ogImageUrl"`
}

type PublicContact struct {
	Email     string `json:"email"`
	QQGroup   string `json:"qqGroup"`
	QQSupport string `json:"qqSupport"`
	QRURL     string `json:"qrUrl"`
}

type PublicImage struct {
	URL string `json:"url"`
	Alt string `json:"alt"`
}

// DisabledView 是官网关闭时的兼容返回体（旧官网解析器认这个形状）。
type DisabledView struct {
	Enabled   bool   `json:"enabled"`
	BrandName string `json:"brandName"`
}

// Normalize 是全量校验的唯一实现。
func Normalize(in SettingsInput) (SettingsInput, error) {
	return normalizeSiteSettings(in, dm.SiteSettings{})
}

func normalizeSiteSettings(in SettingsInput, existing dm.SiteSettings) (SettingsInput, error) {
	in.FaviconURL = strings.TrimSpace(in.FaviconURL)
	in.Hero.VideoURL = strings.TrimSpace(in.Hero.VideoURL)
	in.Hero.VideoPosterURL = strings.TrimSpace(in.Hero.VideoPosterURL)
	in.Hero.ImageURL = strings.TrimSpace(in.Hero.ImageURL)
	in.Hero.PreviewURL = strings.TrimSpace(in.Hero.PreviewURL)
	in.Demo.VideoURL = strings.TrimSpace(in.Demo.VideoURL)
	in.Demo.VideoPosterURL = strings.TrimSpace(in.Demo.VideoPosterURL)
	in.DownloadWindowsURL = strings.TrimSpace(in.DownloadWindowsURL)
	in.DownloadMacURL = strings.TrimSpace(in.DownloadMacURL)
	in.SEO.Title = strings.TrimSpace(in.SEO.Title)
	in.SEO.Description = strings.TrimSpace(in.SEO.Description)
	in.SEO.OGImageURL = strings.TrimSpace(in.SEO.OGImageURL)
	in.Contact.QQGroup = strings.TrimSpace(in.Contact.QQGroup)
	in.Contact.QQSupport = strings.TrimSpace(in.Contact.QQSupport)
	in.Contact.QRURL = strings.TrimSpace(in.Contact.QRURL)
	in.Filing.ICP = strings.TrimSpace(in.Filing.ICP)
	in.Filing.Police = strings.TrimSpace(in.Filing.Police)

	if !maxRunes(in.SEO.Title, 80) {
		return in, invalid("seo_title", "SEO 标题不超过 80 个字符")
	}
	if !maxRunes(in.SEO.Description, 200) {
		return in, invalid("seo_description", "SEO 描述不超过 200 个字符")
	}
	if !maxRunes(in.Contact.QQGroup, 32) || !maxRunes(in.Contact.QQSupport, 32) {
		return in, invalid("contact_qq_group", "QQ 群/客服号不超过 32 个字符")
	}
	if !maxRunes(in.Filing.ICP, 64) || !maxRunes(in.Filing.Police, 64) {
		return in, invalid("icp_number", "备案号不超过 64 个字符")
	}
	if in.Filing.ICP != "" && !hasFilingDigits(in.Filing.ICP) {
		if in.Filing.ICP == existing.ICPNumber {
			in.Filing.ICP = ""
		} else {
			return in, invalid("icp_number", "ICP 备案号需包含至少 6 位连续数字")
		}
	}
	if in.Filing.Police != "" && !hasFilingDigits(in.Filing.Police) {
		if in.Filing.Police == existing.PoliceNumber {
			in.Filing.Police = ""
		} else {
			return in, invalid("police_number", "公安备案号需包含至少 6 位连续数字")
		}
	}

	if err := validateMedia("favicon_url", in.FaviconURL); err != nil {
		return in, err
	}
	for field, v := range map[string]string{
		"hero_video_url":        in.Hero.VideoURL,
		"hero_video_poster_url": in.Hero.VideoPosterURL,
		"hero_image_url":        in.Hero.ImageURL,
		"hero_preview_url":      in.Hero.PreviewURL,
		"demo_video_url":        in.Demo.VideoURL,
		"demo_video_poster_url": in.Demo.VideoPosterURL,
		"og_image_url":          in.SEO.OGImageURL,
		"contact_qr_url":        in.Contact.QRURL,
	} {
		if err := validateMedia(field, v); err != nil {
			return in, err
		}
	}
	if err := validateHTTP("download_windows_url", in.DownloadWindowsURL); err != nil {
		return in, err
	}
	if err := validateHTTP("download_mac_url", in.DownloadMacURL); err != nil {
		return in, err
	}

	if len(in.Gallery) > MaxGalleryItems {
		return in, invalid("gallery", fmt.Sprintf("作品最多 %d 条", MaxGalleryItems))
	}
	gallery := make([]GalleryInput, 0, len(in.Gallery))
	for i, g := range in.Gallery {
		g.VideoURL = strings.TrimSpace(g.VideoURL)
		g.ImageURL = strings.TrimSpace(g.ImageURL)
		g.Alt = strings.TrimSpace(g.Alt)
		if err := validateMedia("gallery.video_url", g.VideoURL); err != nil {
			return in, err
		}
		if err := validateMedia("gallery.image_url", g.ImageURL); err != nil {
			return in, err
		}
		if g.VideoURL == "" && g.ImageURL == "" {
			return in, invalid("gallery", "作品必须至少包含视频或图片")
		}
		if !maxRunes(g.Alt, 200) {
			return in, invalid("gallery.alt", "作品说明不超过 200 个字符")
		}
		g.Sort = i
		gallery = append(gallery, g)
	}
	in.Gallery = gallery

	if len(in.Tutorials) > MaxTutorials {
		return in, invalid("tutorials", fmt.Sprintf("教程最多 %d 条", MaxTutorials))
	}
	tutorials := make([]TutorialInput, 0, len(in.Tutorials))
	for i, t := range in.Tutorials {
		t.Title = strings.TrimSpace(t.Title)
		t.URL = strings.TrimSpace(t.URL)
		t.Kind = strings.ToLower(strings.TrimSpace(t.Kind))
		t.PosterURL = strings.TrimSpace(t.PosterURL)
		if t.Kind == "doc" {
			t.Kind = "link"
		}
		if t.Kind != "link" && t.Kind != "video" {
			return in, invalid("tutorials.kind", "教程类型只能是 link / video")
		}
		if t.Title == "" || !maxRunes(t.Title, MaxTutorialName) {
			return in, invalid("tutorials.title", "教程标题必填且不超过 80 个字符")
		}
		if t.Kind == "video" {
			if err := validateMedia("tutorials.url", t.URL); err != nil {
				return in, err
			}
		} else if !isHTTPURL(t.URL) && !isSitePath(t.URL) {
			return in, invalid("tutorials.url", "教程链接必须是 http(s) 地址或站内路径")
		}
		if t.PosterURL != "" {
			if err := validateMedia("tutorials.poster_url", t.PosterURL); err != nil {
				return in, err
			}
		}
		t.Sort = i
		tutorials = append(tutorials, t)
	}
	in.Tutorials = tutorials

	if len(in.NavLinks) > MaxNavLinks {
		return in, invalid("nav_links", fmt.Sprintf("导航外链最多 %d 条", MaxNavLinks))
	}
	navs := make([]NavLinkInput, 0, len(in.NavLinks))
	for i, n := range in.NavLinks {
		n.Label = strings.TrimSpace(n.Label)
		n.Href = strings.TrimSpace(n.Href)
		if n.Label == "" || !maxRunes(n.Label, MaxNavLabel) {
			return in, invalid("nav_links.label", "导航文案必填且不超过 10 个字符")
		}
		if !isHTTPURL(n.Href) {
			return in, invalid("nav_links.href", "导航地址必须是 http(s) 地址")
		}
		n.Sort = i
		navs = append(navs, n)
	}
	in.NavLinks = navs

	if len(in.Images) > MaxImages {
		return in, invalid("images", fmt.Sprintf("页面图位最多 %d 个", MaxImages))
	}
	seen := map[string]bool{}
	images := make([]ImageInput, 0, len(in.Images))
	for _, img := range in.Images {
		img.SlotKey = strings.TrimSpace(img.SlotKey)
		img.URL = strings.TrimSpace(img.URL)
		img.Alt = strings.TrimSpace(img.Alt)
		if img.SlotKey == "" || len(img.SlotKey) > 64 {
			return in, invalid("images.slot_key", "图位标识必填且不超过 64 个字符")
		}
		if seen[img.SlotKey] {
			return in, invalid("images.slot_key", "图位标识不能重复")
		}
		seen[img.SlotKey] = true
		if err := validateMedia("images.url", img.URL); err != nil {
			return in, err
		}
		if !maxRunes(img.Alt, MaxImageAlt) {
			return in, invalid("images.alt", "图位说明不超过 200 个字符")
		}
		if img.URL == "" {
			continue
		}
		images = append(images, img)
	}
	in.Images = images
	return in, nil
}

// GetSettings 读取单值配置；没有行时返回带 app_id 的零值。
func GetSettings(ctx context.Context, gdb *gorm.DB, appID uint64) (dm.SiteSettings, error) {
	var row dm.SiteSettings
	err := gdb.WithContext(ctx).Where("app_id = ?", appID).Limit(1).Find(&row).Error
	if err != nil {
		return dm.SiteSettings{}, err
	}
	row.AppID = appID
	return row, nil
}

// Save 全量替换官网配置（单事务）。
func Save(ctx context.Context, gdb *gorm.DB, appID uint64, in SettingsInput) error {
	return gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := tx.NowFunc()
		var existing dm.SiteSettings
		err := tx.Where("app_id = ?", appID).Limit(1).Find(&existing).Error
		if err != nil {
			return err
		}
		// 兼容历史脏数据：未修改的旧备案号不阻断本次保存，并在落库时清空；
		// 新提交的非法备案号仍然拒绝。
		in, err = normalizeSiteSettings(in, existing)
		if err != nil {
			return err
		}
		values := map[string]any{
			"app_id":                appID,
			"enabled":               in.Enabled,
			"favicon_url":           in.FaviconURL,
			"hero_video_url":        in.Hero.VideoURL,
			"hero_video_poster_url": in.Hero.VideoPosterURL,
			"hero_image_url":        in.Hero.ImageURL,
			"hero_preview_url":      in.Hero.PreviewURL,
			"demo_video_url":        in.Demo.VideoURL,
			"demo_video_poster_url": in.Demo.VideoPosterURL,
			"download_windows_url":  in.DownloadWindowsURL,
			"download_mac_url":      in.DownloadMacURL,
			"seo_title":             in.SEO.Title,
			"seo_description":       in.SEO.Description,
			"og_image_url":          in.SEO.OGImageURL,
			"contact_qq_group":      in.Contact.QQGroup,
			"contact_qq_support":    in.Contact.QQSupport,
			"contact_qr_url":        in.Contact.QRURL,
			"icp_number":            in.Filing.ICP,
			"police_number":         in.Filing.Police,
			"updated_at":            now,
		}
		if existing.ID == 0 {
			values["created_at"] = now
			if err := tx.Model(&dm.SiteSettings{}).Create(values).Error; err != nil {
				return err
			}
		} else if err := tx.Model(&dm.SiteSettings{}).Where("id = ?", existing.ID).Updates(values).Error; err != nil {
			return err
		}

		for _, table := range []string{
			dm.SiteGalleryItem{}.TableName(),
			dm.SiteTutorial{}.TableName(),
			dm.SiteNavLink{}.TableName(),
			dm.SiteImage{}.TableName(),
		} {
			// 表名来自常量方法，不拼接外部输入。
			if err := tx.Exec("DELETE FROM "+table+" WHERE app_id = ?", appID).Error; err != nil {
				return err
			}
		}

		if len(in.Gallery) > 0 {
			rows := make([]dm.SiteGalleryItem, 0, len(in.Gallery))
			for _, g := range in.Gallery {
				rows = append(rows, dm.SiteGalleryItem{
					AppID: appID, VideoURL: g.VideoURL, ImageURL: g.ImageURL,
					PosterAuto: g.PosterAuto, Alt: g.Alt, Sort: g.Sort,
				})
			}
			if err := tx.Create(&rows).Error; err != nil {
				return err
			}
		}
		if len(in.Tutorials) > 0 {
			rows := make([]dm.SiteTutorial, 0, len(in.Tutorials))
			for _, t := range in.Tutorials {
				rows = append(rows, dm.SiteTutorial{
					AppID: appID, Title: t.Title, Kind: t.Kind, URL: t.URL,
					PosterURL: t.PosterURL, Sort: t.Sort,
				})
			}
			if err := tx.Create(&rows).Error; err != nil {
				return err
			}
		}
		if len(in.NavLinks) > 0 {
			rows := make([]dm.SiteNavLink, 0, len(in.NavLinks))
			for _, n := range in.NavLinks {
				rows = append(rows, dm.SiteNavLink{AppID: appID, Label: n.Label, Href: n.Href, Sort: n.Sort})
			}
			if err := tx.Create(&rows).Error; err != nil {
				return err
			}
		}
		if len(in.Images) > 0 {
			rows := make([]dm.SiteImage, 0, len(in.Images))
			for _, img := range in.Images {
				rows = append(rows, dm.SiteImage{AppID: appID, SlotKey: img.SlotKey, URL: img.URL, Alt: img.Alt})
			}
			if err := tx.Create(&rows).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// AdminOf 组装管理端视图。
func AdminOf(ctx context.Context, gdb *gorm.DB, a *coremodel.App, base string) (AdminView, error) {
	settings, err := GetSettings(ctx, gdb, a.ID)
	if err != nil {
		return AdminView{}, err
	}
	gallery, err := listGallery(ctx, gdb, a.ID)
	if err != nil {
		return AdminView{}, err
	}
	tutorials, err := listTutorials(ctx, gdb, a.ID)
	if err != nil {
		return AdminView{}, err
	}
	navs, err := listNavLinks(ctx, gdb, a.ID)
	if err != nil {
		return AdminView{}, err
	}
	images, err := listImages(ctx, gdb, a.ID)
	if err != nil {
		return AdminView{}, err
	}
	latest, err := app.LatestPublishedOf(ctx, gdb, a.ID)
	if err != nil {
		return AdminView{}, err
	}

	view := AdminView{
		AppID: a.ID, Slug: a.Slug, Enabled: settings.Enabled,
		Brand: BrandView{
			Name: app.DisplayNameOf(a), Tagline: a.Tagline, Description: a.Intro,
			LogoURL: iconref.URL(base, a.LogoIcon), ContactEmail: a.ContactEmail,
		},
		FaviconURL: settings.FaviconURL,
		Hero: HeroView{
			VideoURL: settings.HeroVideoURL, VideoPosterURL: settings.HeroVideoPosterURL,
			ImageURL: settings.HeroImageURL, PreviewURL: settings.HeroPreviewURL,
		},
		Demo:    DemoView{VideoURL: settings.DemoVideoURL, VideoPosterURL: settings.DemoVideoPosterURL},
		Gallery: gallery, Tutorials: tutorials, NavLinks: navs,
		Download: DownloadView{
			WindowsURL: settings.DownloadWindowsURL, WindowsURLEffective: settings.DownloadWindowsURL,
			MacURL: settings.DownloadMacURL,
		},
		SEO:     SEOView{Title: settings.SEOTitle, Description: settings.SEODescription, OGImageURL: settings.OGImageURL},
		Contact: ContactView{QQGroup: settings.ContactQQGroup, QQSupport: settings.ContactQQSupport, QRURL: settings.ContactQRURL},
		Filing:  FilingView{ICP: settings.ICPNumber, Police: settings.PoliceNumber},
		Images:  images,
	}
	if !settings.UpdatedAt.IsZero() {
		t := settings.UpdatedAt
		view.UpdatedAt = &t
	}
	if latest != nil {
		view.Download.Version = latest.Version
		view.Download.ReleaseNotes = latest.ReleaseNotes
		if view.Download.WindowsURLEffective == "" {
			view.Download.WindowsURLEffective = latest.DownloadURL
		}
	}
	return view, nil
}

// PublicOf 组装官网公开视图；调用方负责传入绝对基址。
func PublicOf(ctx context.Context, gdb *gorm.DB, a *coremodel.App, base string) (any, error) {
	settings, err := GetSettings(ctx, gdb, a.ID)
	if err != nil {
		return nil, err
	}
	if !settings.Enabled {
		return DisabledView{Enabled: false, BrandName: app.DisplayNameOf(a)}, nil
	}
	gallery, err := listGallery(ctx, gdb, a.ID)
	if err != nil {
		return nil, err
	}
	tutorials, err := listTutorials(ctx, gdb, a.ID)
	if err != nil {
		return nil, err
	}
	navs, err := listNavLinks(ctx, gdb, a.ID)
	if err != nil {
		return nil, err
	}
	images, err := listImages(ctx, gdb, a.ID)
	if err != nil {
		return nil, err
	}
	latest, err := app.LatestPublishedOf(ctx, gdb, a.ID)
	if err != nil {
		return nil, err
	}

	all := []string{
		settings.FaviconURL, settings.HeroVideoURL, settings.HeroVideoPosterURL,
		settings.HeroImageURL, settings.HeroPreviewURL, settings.DemoVideoURL,
		settings.DemoVideoPosterURL, settings.OGImageURL, settings.ContactQRURL,
	}
	for _, g := range gallery {
		all = append(all, g.VideoURL, g.ImageURL)
	}
	for _, t := range tutorials {
		all = append(all, t.URL, t.PosterURL)
	}
	for _, img := range images {
		all = append(all, img.URL)
	}
	resolver, err := newResolver(ctx, gdb, a.ID, a.Slug, base, all)
	if err != nil {
		return nil, err
	}

	hero := PublicHeroMedia{
		PreviewURL: resolver(settings.HeroPreviewURL), ImageURL: resolver(settings.HeroImageURL),
		VideoURL: resolver(settings.HeroVideoURL), VideoPosterURL: resolver(settings.HeroVideoPosterURL),
	}
	name := app.DisplayNameOf(a)
	seoTitle := settings.SEOTitle
	if seoTitle == "" {
		seoTitle = name + " — 专业 AI 短剧创作工作台"
	}
	seoDesc := settings.SEODescription
	if seoDesc == "" {
		seoDesc = a.Tagline
	}
	if seoDesc == "" {
		seoDesc = a.Intro
	}
	og := settings.OGImageURL
	if og == "" {
		og = settings.HeroPreviewURL
	}
	if og == "" {
		og = settings.HeroImageURL
	}
	windows := settings.DownloadWindowsURL
	version, notes := "", ""
	if latest != nil {
		version, notes = latest.Version, latest.ReleaseNotes
		if windows == "" {
			windows = latest.DownloadURL
		}
	}

	view := SiteView{
		Enabled: true,
		Brand: PublicBrandView{
			Name: name, Tagline: a.Tagline, Description: a.Intro,
			LogoURL: iconref.URL(base, a.LogoIcon), FaviconURL: resolver(settings.FaviconURL),
		},
		Hero:     PublicHeroView{Media: hero, PreviewURL: hero.PreviewURL, ImageURL: hero.ImageURL, VideoURL: hero.VideoURL},
		Demo:     PublicDemoView{VideoURL: resolver(settings.DemoVideoURL), PosterURL: resolver(settings.DemoVideoPosterURL)},
		Gallery:  make([]PublicGallery, 0, len(gallery)),
		Tutorial: make([]PublicTutorial, 0, len(tutorials)),
		NavLinks: make([]PublicNavLink, 0, len(navs)),
		Download: PublicDownload{WindowsURL: windows, MacURL: settings.DownloadMacURL, Version: version, ReleaseNotes: notes},
		SEO:      PublicSEO{Title: seoTitle, Description: seoDesc, OGImageURL: resolver(og)},
		Contact:  PublicContact{Email: a.ContactEmail, QQGroup: settings.ContactQQGroup, QQSupport: settings.ContactQQSupport, QRURL: resolver(settings.ContactQRURL)},
		Filing:   FilingView{ICP: settings.ICPNumber, Police: settings.PoliceNumber},
		Images:   map[string]PublicImage{},
	}
	for _, g := range gallery {
		view.Gallery = append(view.Gallery, PublicGallery{VideoURL: resolver(g.VideoURL), ImageURL: resolver(g.ImageURL), Alt: g.Alt})
	}
	for _, t := range tutorials {
		item := PublicTutorial{Title: t.Title, URL: resolver(t.URL), Kind: t.Kind}
		if t.PosterURL != "" {
			item.PosterURL = resolver(t.PosterURL)
		}
		view.Tutorial = append(view.Tutorial, item)
	}
	for _, n := range navs {
		view.NavLinks = append(view.NavLinks, PublicNavLink{Label: n.Label, Href: n.Href})
	}
	for _, img := range images {
		view.Images[img.SlotKey] = PublicImage{URL: resolver(img.URL), Alt: img.Alt}
	}
	return view, nil
}

func listGallery(ctx context.Context, gdb *gorm.DB, appID uint64) ([]GalleryView, error) {
	var rows []dm.SiteGalleryItem
	if err := gdb.WithContext(ctx).Where("app_id = ?", appID).Order("sort, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]GalleryView, 0, len(rows))
	for _, r := range rows {
		out = append(out, GalleryView{VideoURL: r.VideoURL, ImageURL: r.ImageURL, PosterAuto: r.PosterAuto, Alt: r.Alt, Sort: r.Sort})
	}
	return out, nil
}

func listTutorials(ctx context.Context, gdb *gorm.DB, appID uint64) ([]TutorialView, error) {
	var rows []dm.SiteTutorial
	if err := gdb.WithContext(ctx).Where("app_id = ?", appID).Order("sort, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]TutorialView, 0, len(rows))
	for _, r := range rows {
		out = append(out, TutorialView{Title: r.Title, URL: r.URL, Kind: r.Kind, PosterURL: r.PosterURL, Sort: r.Sort})
	}
	return out, nil
}

func listNavLinks(ctx context.Context, gdb *gorm.DB, appID uint64) ([]NavLinkView, error) {
	var rows []dm.SiteNavLink
	if err := gdb.WithContext(ctx).Where("app_id = ?", appID).Order("sort, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]NavLinkView, 0, len(rows))
	for _, r := range rows {
		out = append(out, NavLinkView{Label: r.Label, Href: r.Href, Sort: r.Sort})
	}
	return out, nil
}

func listImages(ctx context.Context, gdb *gorm.DB, appID uint64) ([]ImageView, error) {
	var rows []dm.SiteImage
	if err := gdb.WithContext(ctx).Where("app_id = ?", appID).Order("slot_key").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]ImageView, 0, len(rows))
	for _, r := range rows {
		out = append(out, ImageView{SlotKey: r.SlotKey, URL: r.URL, Alt: r.Alt})
	}
	return out, nil
}

func newResolver(ctx context.Context, gdb *gorm.DB, appID uint64, slug, base string, refs []string) (func(string) string, error) {
	ids := make([]string, 0, len(refs))
	for _, raw := range refs {
		if id, ok := assetID(raw); ok {
			ids = append(ids, id)
		}
	}
	media := map[string]dm.Media{}
	if len(ids) > 0 {
		var rows []dm.Media
		if err := gdb.WithContext(ctx).Where("app_id = ? AND id IN ?", appID, ids).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			media[r.ID] = r
		}
	}
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	return func(raw string) string {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return ""
		}
		id, ok := assetID(raw)
		if !ok {
			return raw
		}
		if _, ok := media[id]; !ok {
			return ""
		}
		return b + "/api/apps/" + slug + "/assets/" + id
	}, nil
}

func assetID(raw string) (string, bool) {
	const prefix = "asset:"
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, prefix) {
		return "", false
	}
	id := strings.TrimPrefix(raw, prefix)
	if len(id) != 26 {
		return "", false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') {
			return "", false
		}
	}
	return id, true
}

func validateMedia(field, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if _, ok := assetID(raw); ok {
		return nil
	}
	if isHTTPURL(raw) {
		return nil
	}
	return invalid(field, "媒体地址必须是 http(s) 链接或已上传的媒资")
}

func validateHTTP(field, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || isHTTPURL(raw) {
		return nil
	}
	return invalid(field, "下载地址必须是 http(s) 链接")
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func isSitePath(raw string) bool {
	return strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//")
}

func maxRunes(s string, n int) bool { return utf8.RuneCountInString(s) <= n }

// SortGallery 是给迁移/测试用的稳定排序入口（按 sort，再按原顺序）。
func SortGallery(items []GalleryInput) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Sort < items[j].Sort })
}
