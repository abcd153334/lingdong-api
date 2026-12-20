// legacyimport 把旧服务端导出的公告/版本 JSON 导入新服务端。
//
// 输入由旧服务端 Prisma 导出脚本生成；本命令只认 JSON，不引入 MySQL 驱动。
// 旧导出中的 site 字段已忽略（官网能力已下线）。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

type payload struct {
	Releases      []oldRelease      `json:"releases"`
	Announcements []oldAnnouncement `json:"announcements"`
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

// migrationName 保持历史名称不变，避免已导入过的库重复导入公告与版本。
const migrationName = "legacy_site_import_v1"

var errDryRun = errors.New("legacyimport: dry-run")

func main() {
	file := flag.String("file", "", "旧服务端导出的 JSON 文件")
	dry := flag.Bool("dry-run", false, "只校验并打印，不写库")
	flag.Parse()
	if strings.TrimSpace(*file) == "" {
		fmt.Fprintln(os.Stderr, "用法：go run ./cmd/legacyimport -file legacy-export.json [-dry-run]")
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
		fmt.Printf("dry-run 校验通过（事务已回滚）：releases=%d announcements=%d\n", len(p.Releases), len(p.Announcements))
		return
	}
	if err != nil {
		fatal(err)
	}
	fmt.Printf("导入完成：releases=%d announcements=%d\n", len(p.Releases), len(p.Announcements))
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
