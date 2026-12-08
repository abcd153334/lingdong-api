// channel-url-audit 是只读审计工具：列出 Base URL 含版本段的 openai 渠道，
// 以及升级后会被新拼接规则影响的端点。
//
// 它不写库、不发网络请求；建议在从库或备份库执行。
//
// 用法：
//
//	DATABASE_URL='postgres://...' go run ./cmd/channel-url-audit
//	DATABASE_URL='postgres://...' go run ./cmd/channel-url-audit -json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
)

type endpointAudit struct {
	Path       string `json:"path"`
	Overridden bool   `json:"overridden"`
	URL        string `json:"url"`
	WillChange bool   `json:"will_change"`
}

type channelAudit struct {
	ID        uint64          `json:"id"`
	Name      string          `json:"name"`
	BaseURL   string          `json:"base_url"`
	Versioned bool            `json:"versioned"`
	Endpoints []endpointAudit `json:"endpoints"`
}

func main() {
	dsn := flag.String("dsn", os.Getenv("DATABASE_URL"), "PostgreSQL 连接串（默认读 DATABASE_URL）")
	asJSON := flag.Bool("json", false, "以 JSON 输出")
	flag.Parse()
	if *dsn == "" {
		fmt.Fprintln(os.Stderr, "缺少 -dsn 或 DATABASE_URL")
		os.Exit(2)
	}
	gdb, err := db.Init(*dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	var channels []model.Channel
	if err := gdb.Where("adapter_id = ? AND deleted_at IS NULL", "openai").
		Order("id ASC").Find(&channels).Error; err != nil {
		fmt.Fprintln(os.Stderr, "读取渠道失败:", err)
		os.Exit(1)
	}

	out := make([]channelAudit, 0, len(channels))
	for _, ch := range channels {
		decl, err := relay.ParseAdapterConfig([]byte(ch.AdapterConfig))
		if err != nil {
			fmt.Fprintf(os.Stderr, "渠道 %d(%s) adapter_config 解析失败：%v\n", ch.ID, ch.Name, err)
			continue
		}
		versioned := relay.BaseURLHasVersionSegment(ch.BaseURL)
		items := make([]endpointAudit, 0, len(relay.CanonicalPathList()))
		for _, path := range relay.CanonicalPathList() {
			pathID := ""
			if path == relay.PathVideoPoll {
				pathID = "{id}"
			}
			u, err := relay.BuildURL(&relay.ChannelConfig{BaseURL: ch.BaseURL, Decl: decl}, path, pathID)
			if err != nil {
				fmt.Fprintf(os.Stderr, "渠道 %d(%s) 生成 %s URL 失败：%v\n", ch.ID, ch.Name, path, err)
				continue
			}
			_, overridden := decl.PathOverrides[path]
			items = append(items, endpointAudit{
				Path:       path,
				Overridden: overridden,
				URL:        u,
				WillChange: versioned && !overridden,
			})
		}
		out = append(out, channelAudit{
			ID: ch.ID, Name: ch.Name, BaseURL: ch.BaseURL, Versioned: versioned, Endpoints: items,
		})
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAME\tBASE_URL\tVERSIONED")
	for _, ch := range out {
		fmt.Fprintf(w, "%d\t%s\t%s\t%v\n", ch.ID, ch.Name, ch.BaseURL, ch.Versioned)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "ID\tPATH\tOVERRIDDEN\tWILL_CHANGE\tURL")
	for _, ch := range out {
		for _, ep := range ch.Endpoints {
			fmt.Fprintf(w, "%d\t%s\t%v\t%v\t%s\n", ch.ID, ep.Path, ep.Overridden, ep.WillChange, ep.URL)
		}
	}
	if err := w.Flush(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
