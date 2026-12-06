// appadmin 是应用包卸载时的数据清理入口。
//
// 只删除 app_<slug>_ 前缀的模块表；核心 apps / app_notices / app_releases 不动。
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
)

func main() {
	slug := flag.String("slug", "", "应用标识（目录名）")
	purge := flag.Bool("purge", false, "删除 app_<slug>_ 前缀的模块表")
	flag.Parse()
	if strings.TrimSpace(*slug) == "" {
		fmt.Fprintln(os.Stderr, "用法：go run ./cmd/appadmin purge --slug <slug>")
		os.Exit(2)
	}
	if !*purge {
		fmt.Fprintln(os.Stderr, "当前只支持 purge：请加 --purge")
		os.Exit(2)
	}
	conf.Load()
	gdb, err := db.Init(conf.EnvConfig().DatabaseURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	prefix := "app_" + strings.ReplaceAll(*slug, "-", "_") + "_"
	var tables []string
	if err := gdb.Raw(`SELECT table_name FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name LIKE ?`, prefix+"%").Scan(&tables).Error; err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, t := range tables {
		if err := gdb.Exec("DROP TABLE IF EXISTS " + quoteIdent(t)).Error; err != nil {
			fmt.Fprintf(os.Stderr, "删除 %s 失败：%v\n", t, err)
			os.Exit(1)
		}
		fmt.Println("dropped", t)
	}
	fmt.Printf("完成：删除 %d 张模块表（对象存储里的孤儿媒资需运维按无引用清理）\n", len(tables))
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
