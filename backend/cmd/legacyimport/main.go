// legacyimport 把旧官网/公告/版本导出 JSON 导入新服务端。
//
// 输入由旧服务端 Prisma 导出脚本生成；本命令只认 JSON，不引入 MySQL 驱动。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	siteService "lingdong-api/apps/default/service"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

type payload struct {
	Site          *siteSettings     `json:"site"`
	Releases      []oldRelease      `json:"releases"`
	Announcements []oldAnnouncement `json:"announcements"`
}

type siteSettings struct {
	Enabled            bool   `json:"enabled"`
	BrandName          string `json:"brandName"`
	Tagline            string `json:"tagline"`
	Description        string `json:"description"`
	LogoURL            string `json:"logoUrl"`
	FaviconURL         string `json:"faviconUrl"`
	HeroImageURL       string `json:"heroImageUrl"`
	HeroPreviewURL     string `json:"heroPreviewUrl"`
	HeroVideoURL       string `json:"heroVideoUrl"`
	HeroVideoPosterURL string `json:"heroVideoPosterUrl"`
	DemoVideoURL       string `json:"demoVideoUrl"`
	DemoVideoPosterURL string `json:"demoVideoPosterUrl"`
	GalleryJSON        string `json:"galleryJson"`
	TutorialsJSON      string `json:"tutorialsJson"`
	NavLinksJSON       string `json:"navLinksJson"`
	ImagesJSON         string `json:"imagesJson"`
	ContactEmail       string `json:"contactEmail"`
	ContactQQGroup     string `json:"contactQqGroup"`
	ContactQQSupport   string `json:"contactQqSupport"`
	ContactQRURL       string `json:"contactQrUrl"`
	ICPNumber          string `json:"icpNumber"`
	PoliceNumber       string `json:"policeNumber"`
	SEOTitle           string `json:"seoTitle"`
	SEODescription     string `json:"seoDescription"`
	OGImageURL         string `json:"ogImageUrl"`
	DownloadWindowsURL string `json:"downloadWindowsUrl"`
	DownloadMacURL     string `json:"downloadMacUrl"`
}

type oldRelease struct {
	Version      string    `json:"version"`
	ReleaseNotes string    `json:"releaseNotes"`
	DownloadURL  string    `json:"downloadUrl"`
	ForceUpdate  bool      `json:"forceUpdate"`
	PublishedAt  time.Time `json:"publishedAt"`
}

type oldAnnouncement struct {
	Title       string    `json:"title"`
	Content     string    `json:"content"`
	PublishedAt time.Time `json:"publishedAt"`
	IsActive    bool      `json:"isActive"`
}

type galleryItem struct {
	VideoURL   string `json:"videoUrl"`
	ImageURL   string `json:"imageUrl"`
	PosterAuto bool   `json:"posterAuto"`
	Alt        string `json:"alt"`
	Sort       int    `json:"sort"`
}

type tutorialItem struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	Kind      string `json:"kind"`
	PosterURL string `json:"posterUrl"`
	Sort      int    `json:"sort"`
}

type navLink struct {
	Label string `json:"label"`
	Href  string `json:"href"`
	Sort  int    `json:"sort"`
}

type imageItem struct {
	URL string `json:"url"`
	Alt string `json:"alt"`
}

const migrationName = "legacy_site_import_v1"

var errDryRun = errors.New("legacyimport: dry-run")

func main() {
	file := flag.String("file", "", "旧服务端导出的 JSON 文件")
	legacyBase := flag.String("legacy-base-url", "", "旧服务端公网地址；用于把 /v1/media/... 相对媒资改写成绝对地址")
	dry := flag.Bool("dry-run", false, "只校验并打印，不写库")
	flag.Parse()
	if strings.TrimSpace(*file) == "" {
		fmt.Fprintln(os.Stderr, "用法：go run ./cmd/legacyimport -file legacy-site.json [-dry-run]")
		os.Exit(2)
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		fatal(err)
	}
	var p payload
	if err := json.Unmarshal(raw, &p); err != nil {
		fatal(fmt.Errorf("解析 JSON: %w", err))
	}
	conf.Load()
	gdb, err := db.Init(conf.EnvConfig().DatabaseURL)
	if err != nil {
		fatal(err)
	}
	var done int64
	if err := gdb.Model(&model.DataMigration{}).Where("name = ?", migrationName).Count(&done).Error; err != nil {
		fatal(err)
	}
	if done > 0 {
		fmt.Println("已执行过", migrationName, "，跳过")
		return
	}

	var app model.App
	if err := gdb.Where("slug = ?", "default").Limit(1).Find(&app).Error; err != nil {
		fatal(err)
	}
	if app.ID == 0 {
		fatal(fmt.Errorf("默认应用 default 不存在，请先启动一次服务端完成 Seed"))
	}

	err = gdb.Transaction(func(tx *gorm.DB) error {
		if p.Site != nil {
			if err := importSite(tx, &app, p.Site, *legacyBase); err != nil {
				return err
			}
		}
		for _, r := range p.Releases {
			var n int64
			if err := tx.Model(&model.AppRelease{}).Where("app_id = ? AND version = ?", app.ID, r.Version).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				continue
			}
			row := model.AppRelease{
				AppID: app.ID, Version: r.Version, ReleaseNotes: r.ReleaseNotes,
				DownloadURL: r.DownloadURL, ForceUpdate: r.ForceUpdate,
				Status: model.AppReleasePublished, PublishedAt: &r.PublishedAt,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		for _, a := range p.Announcements {
			title := truncateRunes(strings.TrimSpace(a.Title), 100)
			content := truncateRunes(strings.TrimSpace(a.Content), 2000)
			if title == "" || content == "" {
				continue
			}
			starts := a.PublishedAt
			row := map[string]any{
				"app_id": app.ID, "title": title, "content": content, "level": model.AppNoticeLevelInfo,
				"enabled": a.IsActive, "starts_at": starts, "ends_at": nil,
				"created_at": starts, "updated_at": time.Now().UTC(),
			}
			if err := tx.Table(model.AppNotice{}.TableName()).Create(row).Error; err != nil {
				return err
			}
		}
		if *dry {
			return errDryRun
		}
		return tx.Create(&model.DataMigration{Name: migrationName, AppliedAt: time.Now().UTC()}).Error
	})
	if errors.Is(err, errDryRun) {
		fmt.Printf("dry-run 校验通过（事务已回滚）：releases=%d announcements=%d site=%v\n", len(p.Releases), len(p.Announcements), p.Site != nil)
		return
	}
	if err != nil {
		fatal(err)
	}
	fmt.Printf("导入完成：releases=%d announcements=%d site=%v\n", len(p.Releases), len(p.Announcements), p.Site != nil)
}

func importSite(tx *gorm.DB, app *model.App, s *siteSettings, legacyBase string) error {
	// 品牌字段只在为空时回填，绝不覆盖运营已改过的值。
	updates := map[string]any{}
	if strings.TrimSpace(app.DisplayName) == "" && strings.TrimSpace(s.BrandName) != "" {
		updates["display_name"] = strings.TrimSpace(s.BrandName)
	}
	if strings.TrimSpace(app.Tagline) == "" && strings.TrimSpace(s.Tagline) != "" {
		updates["tagline"] = strings.TrimSpace(s.Tagline)
	}
	if strings.TrimSpace(app.Intro) == "" && strings.TrimSpace(s.Description) != "" {
		updates["intro"] = strings.TrimSpace(s.Description)
	}
	if strings.TrimSpace(app.ContactEmail) == "" && strings.TrimSpace(s.ContactEmail) != "" {
		updates["contact_email"] = strings.TrimSpace(s.ContactEmail)
	}
	if strings.TrimSpace(app.LogoIcon) == "" && strings.TrimSpace(s.LogoURL) != "" {
		fmt.Printf("警告：旧 Logo 是 URL（%s），核心品牌只收图标令牌，需运营在品牌页重新上传\n", s.LogoURL)
	}
	if len(updates) > 0 {
		if err := tx.Model(&model.App{}).Where("id = ?", app.ID).Updates(updates).Error; err != nil {
			return err
		}
	}

	in := siteService.SettingsInput{
		Enabled: s.Enabled, FaviconURL: absolutize(s.FaviconURL, legacyBase),
		Hero: siteService.HeroInput{
			VideoURL: absolutize(s.HeroVideoURL, legacyBase), VideoPosterURL: absolutize(s.HeroVideoPosterURL, legacyBase),
			ImageURL: absolutize(s.HeroImageURL, legacyBase), PreviewURL: absolutize(s.HeroPreviewURL, legacyBase),
		},
		Demo: siteService.DemoInput{
			VideoURL: absolutize(s.DemoVideoURL, legacyBase), VideoPosterURL: absolutize(s.DemoVideoPosterURL, legacyBase),
		},
		DownloadWindowsURL: s.DownloadWindowsURL, DownloadMacURL: s.DownloadMacURL,
		SEO: siteService.SEOInput{
			Title: s.SEOTitle, Description: s.SEODescription, OGImageURL: absolutize(s.OGImageURL, legacyBase),
		},
		Contact: siteService.ContactInput{
			QQGroup: s.ContactQQGroup, QQSupport: s.ContactQQSupport, QRURL: absolutize(s.ContactQRURL, legacyBase),
		},
		Filing: siteService.FilingInput{ICP: s.ICPNumber, Police: s.PoliceNumber},
	}
	appendGallery(&in.Gallery, s.GalleryJSON, legacyBase)
	appendTutorials(&in.Tutorials, s.TutorialsJSON, legacyBase)
	appendNavLinks(&in.NavLinks, s.NavLinksJSON)
	appendImages(&in.Images, s.ImagesJSON, legacyBase)
	return siteService.Save(context.Background(), tx, app.ID, in)
}

func appendGallery(dst *[]siteService.GalleryInput, raw, legacyBase string) {
	if strings.TrimSpace(raw) == "" {
		return
	}
	var items []galleryItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Sort < items[j].Sort })
	for _, it := range items {
		*dst = append(*dst, siteService.GalleryInput{
			VideoURL: absolutize(it.VideoURL, legacyBase), ImageURL: absolutize(it.ImageURL, legacyBase),
			PosterAuto: it.PosterAuto, Alt: it.Alt,
		})
	}
}

func appendTutorials(dst *[]siteService.TutorialInput, raw, legacyBase string) {
	if strings.TrimSpace(raw) == "" {
		return
	}
	var items []tutorialItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Sort < items[j].Sort })
	for _, it := range items {
		*dst = append(*dst, siteService.TutorialInput{
			Title: it.Title, URL: absolutize(it.URL, legacyBase), Kind: it.Kind,
			PosterURL: absolutize(it.PosterURL, legacyBase),
		})
	}
}

func appendNavLinks(dst *[]siteService.NavLinkInput, raw string) {
	if strings.TrimSpace(raw) == "" {
		return
	}
	var items []navLink
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Sort < items[j].Sort })
	for _, it := range items {
		*dst = append(*dst, siteService.NavLinkInput{Label: it.Label, Href: it.Href})
	}
}

func appendImages(dst *[]siteService.ImageInput, raw, legacyBase string) {
	if strings.TrimSpace(raw) == "" {
		return
	}
	var m map[string]imageItem
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return
	}
	for key, item := range m {
		*dst = append(*dst, siteService.ImageInput{SlotKey: key, URL: absolutize(item.URL, legacyBase), Alt: item.Alt})
	}
}

func absolutize(raw, base string) string {
	raw = strings.TrimSpace(raw)
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if raw == "" || base == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return raw
	}
	return base + raw
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
