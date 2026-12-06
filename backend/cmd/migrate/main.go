// 迁移工具入口：既有计费整改迁移 + 可选的 schema/大表索引预迁移。
//
// 默认行为保持不变：不带 flag 时只跑 M28/M29/M30 的 dry-run。
// 新增模式：
//
//	-verify            只读校验 schema 与全部索引（缺失/INVALID 退出 1）
//	-schema            无 -apply 时等价 -verify；带 -apply 执行完整 AutoMigrate
//	-concurrent        无 -apply 时列出待建大表索引；带 -apply 用 CONCURRENTLY 创建
//	-all               schema + concurrent（默认仍不跑计费迁移）
//
// 所有写模式都在 db.WithMigrationLock 内执行，避免与启动中的实例并发 DDL。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/logger"
)

func main() {
	dsn := flag.String("dsn", os.Getenv("DATABASE_URL"), "PostgreSQL 连接串（默认读 DATABASE_URL）")
	apply := flag.Bool("apply", false, "真正写库（默认只算不写）")
	skipBackup := flag.Bool("no-backup", false, "跳过备份表（不建议：迁移不可逆）")
	schema := flag.Bool("schema", false, "schema 模式：无 -apply 等价 -verify；带 -apply 执行 AutoMigrate")
	concurrent := flag.Bool("concurrent", false, "大表索引：无 -apply 只列计划；带 -apply 用 CONCURRENTLY 创建")
	verify := flag.Bool("verify", false, "只读校验 schema 与全部索引")
	all := flag.Bool("all", false, "schema + concurrent（带 -apply 时再跑计费迁移）")
	flag.Parse()

	logger.Init("info")
	defer logger.Sync()

	if *dsn == "" {
		fmt.Fprintln(os.Stderr, "缺少 -dsn 或 DATABASE_URL")
		os.Exit(2)
	}
	gdb, err := db.Init(*dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// -concurrent 单独使用时只列计划：它不依赖 schema 是否已迁移。
	if *concurrent && !*apply && !*schema && !*all && !*verify {
		printConcurrentPlan()
		return
	}

	// 只读校验：verify / 未带 -apply 的 schema/all。
	if *verify || (*schema && !*apply) || (*all && !*apply) {
		if err := db.VerifySchema(gdb); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := db.VerifyIndexesStrict(gdb); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if *all {
			printConcurrentPlan()
		}
		fmt.Println("schema 与索引校验通过")
		return
	}

	// DDL 模式：必须在迁移锁内执行，避免与启动实例并发。
	if *schema || *concurrent || *all {
		if err := db.WithMigrationLock(gdb, func() error {
			if *schema || *all {
				if err := db.AutoMigrate(gdb); err != nil {
					return fmt.Errorf("AutoMigrate: %w", err)
				}
				fmt.Println("schema 迁移完成")
			}
			if *concurrent || *all {
				plan, err := db.EnsureIndexesConcurrent(gdb, true)
				fmt.Printf("大表索引计划（%d）：%v\n", len(plan), plan)
				if err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	// 计费迁移：默认路径保持原行为；-schema/-concurrent 单独使用时不再隐式触发。
	billingSelected := *all || (!*schema && !*concurrent && !*verify)
	if !billingSelected {
		return
	}

	if *apply && !*skipBackup {
		stamp := time.Now().Format("20060102_150405")
		for _, src := range []string{
			"models", "packages",
			// M30 会改这些表的金额列，整表备份（含余额与流水，事后可逐行对比）。
			"users", "api_keys", "transactions", "usages", "usage_daily",
			"orders", "redeem_codes", "tasks",
		} {
			table := src + "_backup_m30_" + stamp
			if err := gdb.Exec("CREATE TABLE " + table + " AS SELECT * FROM " + src).Error; err != nil {
				fmt.Fprintf(os.Stderr, "备份 %s 失败，已中止迁移: %v\n", src, err)
				os.Exit(1)
			}
			fmt.Printf("已备份 %s → %s\n", src, table)
		}
	}

	rep, err := db.MigrateBillingUnits(gdb, !*apply)
	if err != nil {
		fmt.Fprintf(os.Stderr, "迁移失败: %v\n", err)
		os.Exit(1)
	}
	out, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(out))
	if rep.Skipped {
		fmt.Println("已迁移过（data_migrations 有标记），本次未做任何改动。")
	}

	// M29：套餐售价回填（price_cny_cent → price_cent）。
	// 与 M28 同一条命令执行：两者都是「计费单位换锚」留下的存量数据，
	// 分两次跑只会出现"模型能用了但套餐全买不了"的中间态。
	prep, err := db.MigratePackagesPrice(gdb, !*apply)
	if err != nil {
		fmt.Fprintf(os.Stderr, "套餐售价回填失败: %v\n", err)
		os.Exit(1)
	}
	pout, _ := json.MarshalIndent(prep, "", "  ")
	fmt.Println(string(pout))
	if prep.Skipped {
		fmt.Println("套餐售价已回填过（或无需回填），本次未做任何改动。")
	}

	// M30：存量账务从「额度」搬到「微」。
	// 这一步不动就上线，存量用户余额会全部显示 0（钱并没丢，但界面上看不到）。
	lrep, err := db.MigrateLedgerUnits(gdb, !*apply)
	if err != nil {
		fmt.Fprintf(os.Stderr, "账务单位搬迁失败: %v\n", err)
		os.Exit(1)
	}
	lout, _ := json.MarshalIndent(lrep, "", "  ")
	fmt.Println(string(lout))
	if lrep.Skipped {
		fmt.Println("账务单位已搬迁过（或无需搬迁），本次未做任何改动。")
	}
}

func printConcurrentPlan() {
	plan := db.ConcurrentIndexPlan()
	fmt.Printf("待创建大表索引（%d）：\n", len(plan))
	for _, name := range plan {
		fmt.Println("  -", name)
	}
}
