package logs

import (
	"context"
	"encoding/json"
	"time"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

// IOForUsage 读取指定 usage 的报文明细（不存在/已清理返回 nil）。
//
// 给管理台任务详情复用：任务详情本身不查 usages，只需要知道这条任务对应的
// usage_id 上的 call_io。导出这一层，避免 controller 直接拼 SQL 或复制投影。
func IOForUsage(ctx context.Context, usageID uint64) *IOView {
	if usageID == 0 {
		return nil
	}
	io, err := ioOf(ctx, usageID)
	if err != nil {
		return nil
	}
	return io
}

// ioOf 读取报文明细（不存在返回 nil，不视为错误：报文可能已被保留策略清掉）。
func ioOf(ctx context.Context, usageID uint64) (*IOView, error) {
	var row model.CallIO
	if err := db.DB.WithContext(ctx).Where("usage_id = ?", usageID).First(&row).Error; err != nil {
		return nil, err
	}
	out := &IOView{
		ReqRaw: row.ReqRaw, ReqBytes: row.ReqBytes, ReqSHA256: row.ReqSHA256,
		ReqTruncated: row.ReqTruncated, ReqSource: row.ReqSource,
		RespRaw: row.RespRaw, RespError: row.RespError, RespBytes: row.RespBytes,
		DeliveredRaw: row.DeliveredRaw,
		SSEFrames:    row.SSEFrames, RespSource: row.RespSource, BodyMode: row.BodyMode,
		UpstreamRaw: row.UpstreamRaw, UpstreamBytes: row.UpstreamBytes,
		UpstreamTruncated: row.UpstreamTruncated, UpstreamSource: row.UpstreamSource,
		UpstreamURL: row.UpstreamURL, UpstreamStatus: row.UpstreamStatus,
		UpstreamAttempts: row.UpstreamAttempts,
	}
	// 历史行没有 resp_source 列值时，按「有正文就是原文」兜底。
	if out.RespSource == "" && row.RespRaw != "" {
		out.RespSource = "raw"
	}
	if len(row.Media) > 0 {
		_ = json.Unmarshal(row.Media, &out.Media)
	}
	return out, nil
}

// billingFacts 从定价快照派生「计费方式」与「结算币种」。
//
// 为什么单独拎出来：快照会被门户裁剪清空，而这两项必须留下 ——
//   - BillingMode 决定前端用哪个结论模板（按量/按次/按规格）；
//   - Currency 决定用哪个符号（$0.12 与 ¥0.86 不是同一个数）。
func billingFacts(raw []byte) (mode string, currency string) {
	var s struct {
		BillingMode string `json:"billing_mode"`
		Currency    string `json:"currency"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return "", ""
	}
	return s.BillingMode, currencyOr(s.Currency)
}

// currencyOr 返回金额展示币种：行为空（老记录、字段缺失）时按当前结算币种。
func currencyOr(c string) string {
	if code, ok := conf.NormalizeCurrency(c); ok {
		return code
	}
	return conf.SiteCurrency()
}

// taskFallbackIO 在没有 call_io 行时，用 tasks 里的报文与用量原文拼一个视图。
//
// 存在的意义：C1-R3 之前创建的异步任务没有报文行，但 tasks.request_params
// 从 S7 起就一直有 —— 不给兜底，那些历史记录在详情页永远是"未采集"，
// 而用户会认为是新功能坏了。
//
// ★ 首选 tasks.submit_body（提交时真正发往上游的报文），只有它缺失时才
// 降级用 request_params，并明确标 ReqSource=snapshot。request_params 是
// 解析后的计费快照（含 seconds/resolution 等内部字段），不能冒充请求体。
func taskFallbackIO(ctx context.Context, taskID uint64) *IOView {
	if taskID == 0 {
		return nil
	}
	var row model.Task
	if err := db.DB.WithContext(ctx).Unscoped().
		Select("request_params, submit_body, upstream_usage").First(&row, taskID).Error; err != nil {
		return nil
	}
	out := &IOView{}
	if len(row.RequestParams) > 0 && string(row.RequestParams) != "null" {
		out.ParamsSnapshot = string(row.RequestParams)
	}
	if len(row.SubmitBody) > 0 && string(row.SubmitBody) != "null" {
		out.ReqRaw = string(row.SubmitBody)
		out.ReqBytes = int64(len(row.SubmitBody))
		out.ReqSource = "submit_body"
	} else if out.ParamsSnapshot != "" {
		out.ReqRaw = out.ParamsSnapshot
		out.ReqBytes = int64(len(out.ParamsSnapshot))
		out.ReqSource = "snapshot"
	}
	if len(row.UpstreamUsage) > 0 && string(row.UpstreamUsage) != "null" {
		out.RespRaw = string(row.UpstreamUsage)
		out.RespSource = "usage"
	}
	if out.ReqRaw == "" && out.RespRaw == "" {
		return nil
	}
	return out
}

// artifactRefs 把任务产物转成对外清单。
//
// 归一规则只有 model.ArtifactListing 一处（跳过过期、稠密重编号、生效 MIME、渲染档）。
// 不能直接调 task.ArtifactsOf：relay → logs → task → relay 是**已存在的**导入环，
// 编译期就会炸 —— 所以这里只查库，规则复用 model。
func artifactRefs(ctx context.Context, taskID uint64) []model.Artifact {
	if taskID == 0 {
		return nil
	}
	var rows []model.File
	if err := db.DB.WithContext(ctx).
		Where("task_id = ?", taskID).
		Order("artifact_index ASC").
		Find(&rows).Error; err != nil {
		return nil
	}
	return model.ArtifactListing(rows, time.Now())
}
