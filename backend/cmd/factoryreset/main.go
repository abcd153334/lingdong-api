// factoryreset 把当前实例的渠道 / 模型 / 绑定 / 能力 / 契约恢复为出厂预设。
//
// 语义（与「恢复出厂」一致）：
//   - 删除全部渠道、模型、绑定、能力规则、参数档案（model_profiles）、契约，以及 builtin_presets.* 进度标记；
//   - 重新执行 presets.Seed，按 presets_builtin.json 重建出厂内容（渠道停用、模型停用）；
//   - 渠道上**已填写且能解密**的密钥原样保留并回写到同名同源的出厂渠道。
//
// 默认 dry-run，只打印将发生什么；加 -apply 才写库。
//
// 用法（在 backend 目录执行，确保读到 backend/.env）：
//
//	go run ./cmd/factoryreset -env .env -apply
package main

import (
	"flag"
	"fmt"
	"os"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	channelsvc "lingdong-api/internal/service/channel"
	"lingdong-api/internal/service/presets"
)

type savedChannel struct {
	AdapterID string
	BaseURL   string
	Name      string
	Keys      model.JSON
	KeyMeta   model.JSON
}

func main() {
	dsn := flag.String("dsn", "", "PostgreSQL 连接串（默认读 .env 的 DATABASE_URL）")
	envPath := flag.String("env", ".env", ".env 路径")
	apply := flag.Bool("apply", false, "真正写库（默认只打印）")
	flag.Parse()

	logger.Init("warn")
	defer logger.Sync()

	env := conf.LoadPath(*envPath)
	if *dsn == "" {
		*dsn = env.DatabaseURL
	}
	if *dsn == "" {
		fmt.Fprintln(os.Stderr, "缺少 DATABASE_URL：用 -dsn 指定，或确认 .env 存在")
		os.Exit(2)
	}
	if !env.BuiltinPresets {
		fmt.Fprintln(os.Stderr, "LD_BUILTIN_PRESETS 未开启：恢复出厂需要写内置预设")
		os.Exit(2)
	}

	gdb, err := db.Init(*dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "连接数据库失败:", err)
		os.Exit(1)
	}

	saved, err := collectKeys(gdb)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取渠道密钥失败:", err)
		os.Exit(1)
	}
	fmt.Printf("可保留密钥的渠道 %d 条：\n", len(saved))
	for _, s := range saved {
		fmt.Printf("  - %s (%s, %s)\n", s.Name, s.AdapterID, s.BaseURL)
	}

	var counts struct {
		Channels int64
		Models   int64
		Bindings int64
		Caps     int64
		Contract int64
	}
	gdb.Model(&model.Channel{}).Count(&counts.Channels)
	gdb.Model(&model.Model{}).Count(&counts.Models)
	gdb.Model(&model.ModelBinding{}).Count(&counts.Bindings)
	gdb.Model(&model.ModelCapabilityConfig{}).Count(&counts.Caps)
	gdb.Model(&model.ModelContract{}).Count(&counts.Contract)

	fmt.Printf("将清空：channels=%d models=%d bindings=%d capabilities=%d contracts=%d\n",
		counts.Channels, counts.Models, counts.Bindings, counts.Caps, counts.Contract)
	if !*apply {
		fmt.Println("（dry-run，未写库；加 -apply 执行）")
		return
	}

	if err := reset(gdb); err != nil {
		fmt.Fprintln(os.Stderr, "恢复出厂失败:", err)
		os.Exit(1)
	}
	if err := presets.Seed(gdb); err != nil {
		fmt.Fprintln(os.Stderr, "写入出厂预设失败:", err)
		os.Exit(1)
	}
	if err := restoreKeys(gdb, saved); err != nil {
		fmt.Fprintln(os.Stderr, "回写密钥失败:", err)
		os.Exit(1)
	}

	var after struct {
		Channels int64
		Models   int64
		Bindings int64
	}
	gdb.Model(&model.Channel{}).Count(&after.Channels)
	gdb.Model(&model.Model{}).Count(&after.Models)
	gdb.Model(&model.ModelBinding{}).Count(&after.Bindings)
	fmt.Printf("完成：channels=%d models=%d bindings=%d\n", after.Channels, after.Models, after.Bindings)
}

// collectKeys 读取当前渠道，保留能成功解密的密钥（原密文 + key_meta）。
func collectKeys(gdb *gorm.DB) ([]savedChannel, error) {
	var rows []model.Channel
	if err := gdb.Where("deleted_at IS NULL").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]savedChannel, 0, len(rows))
	for _, ch := range rows {
		if len(channelsvc.DecryptKeys(ch.Keys)) == 0 {
			continue
		}
		out = append(out, savedChannel{
			AdapterID: ch.AdapterID,
			BaseURL:   channelsvc.NormalizeBaseURL(ch.BaseURL),
			Name:      ch.Name,
			Keys:      ch.Keys,
			KeyMeta:   ch.KeyMeta,
		})
	}
	return out, nil
}

func reset(gdb *gorm.DB) error {
	return gdb.Transaction(func(tx *gorm.DB) error {
		/*
		 * model_profiles 是管理员对单个模型的参数默认值覆盖（`param_defaults`），
		 * 不属于出厂内容；不删它，恢复出厂后「参数默认值」仍是上一次的人工值，
		 * 界面看起来像"出厂声明"，实际是旧配置。必须与能力/契约一起清掉。
		 */
		for _, table := range []string{
			"model_bindings", "model_capabilities", "model_profiles", "model_contracts", "models", "channels",
		} {
			if err := tx.Exec("DELETE FROM " + table).Error; err != nil {
				return fmt.Errorf("清空 %s: %w", table, err)
			}
		}
		if err := tx.Where("key LIKE ?", "builtin_presets.%").Delete(&model.SystemConfig{}).Error; err != nil {
			return fmt.Errorf("清空预设标记: %w", err)
		}
		return nil
	})
}

// restoreKeys 把保留下来的密钥回写到同名同源的出厂渠道。
//
// 匹配顺序：适配器 + 归一化 BaseURL + 名称精确匹配；名称对不上时仅在
// 「同适配器 + 同 BaseURL 的唯一候选」下复用，避免把 Metaso 标准/优先两套密钥互换。
func restoreKeys(gdb *gorm.DB, saved []savedChannel) error {
	var channels []model.Channel
	if err := gdb.Where("deleted_at IS NULL AND preset_group <> ''").Find(&channels).Error; err != nil {
		return err
	}
	restored := 0
	for i := range channels {
		ch := channels[i]
		s, ok := matchSaved(saved, ch)
		if !ok {
			continue
		}
		updates := map[string]any{"keys": s.Keys, "key_meta": s.KeyMeta}
		if err := gdb.Model(&model.Channel{}).Where("id = ?", ch.ID).Updates(updates).Error; err != nil {
			return fmt.Errorf("回写渠道 %s 密钥: %w", ch.Name, err)
		}
		restored++
		fmt.Printf("  已回写密钥：%s\n", ch.Name)
	}
	fmt.Printf("密钥回写完成：%d 条\n", restored)
	return nil
}

func matchSaved(saved []savedChannel, ch model.Channel) (savedChannel, bool) {
	base := channelsvc.NormalizeBaseURL(ch.BaseURL)
	for _, s := range saved {
		if s.AdapterID == ch.AdapterID && s.BaseURL == base && s.Name == ch.Name {
			return s, true
		}
	}
	var cands []savedChannel
	for _, s := range saved {
		if s.AdapterID == ch.AdapterID && s.BaseURL == base {
			cands = append(cands, s)
		}
	}
	if len(cands) == 1 {
		return cands[0], true
	}
	return savedChannel{}, false
}
