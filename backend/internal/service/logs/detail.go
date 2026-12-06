package logs

import (
	"context"
	"encoding/json"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/appref"
	"lingdong-api/internal/service/iconindex"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/taskview"
)

// taskViewOf 读取关联的异步任务并投影成**全站统一的任务对象**（任务被清理时返回 nil）。
//
// 用 Unscoped：软删的任务仍应能显示"已删除"，而不是让链路彻底断掉。
//
// 产物清单在这里一起查（只多一次索引查询）：详情是唯一需要 contents 的地方，
// 列表路径根本不调本函数。归一规则只有 model.ArtifactListing 一处
// （跳过过期、稠密重编号、生效 MIME、渲染档）；不能直接调 task.ArtifactsOf ——
// relay → logs → task → relay 是**已存在的**导入环，编译期就会炸。
func taskViewOf(ctx context.Context, taskID uint64, contentBase string, usage taskview.ViewUsage) (*taskview.View, string, error) {
	if taskID == 0 {
		return nil, "", nil
	}
	var row model.Task
	if err := db.DB.WithContext(ctx).Unscoped().
		// 必须带 id：First 依赖主键列回填，漏了它 row.ID 恒 0，视图里的 id 会静默变 "0"。
		// 不带 error_msg 等敏感列：任务对象只下发分类文案（见 taskview.ViewError）。
		Select("id, public_id, status, model, modality, kind, error_msg, created_at, updated_at, deadline_at").
		First(&row, taskID).Error; err != nil {
		return nil, "", err
	}
	v := taskview.ViewOf(&row, taskview.ViewOptions{
		ContentBase: contentBase, Artifacts: artifactRefs(ctx, taskID), Usage: usage,
	})
	// error_msg 只作为**伴随字段**返回，不进 View（见 Detail.TaskErrorMsg 注释）。
	return &v, row.ErrorMsg, nil
}

// DetailByID 按 id 查单条记录详情（scope=hot/archive）。
// 返回 (nil, nil) 表示不存在（由调用方决定 404 还是别的语义）。
//
// contentBase 是**本次请求所在入口**的任务产物前缀（`/api/admin/tasks`、
// `/api/portal/tasks`、`<origin>/v1/tasks`）：同一份产物在三处下发，
// 写死一个前缀会让另外两处给出必然 401/404 的死链。
func DetailByID(ctx context.Context, scope string, id uint64, base, contentBase string) (*Detail, error) {
	return detailByID(ctx, scope, id, 0, base, contentBase)
}

// DetailByIDForUser 是门户版本：**越权过滤写在 SQL 里**（WHERE user_id = ?）。
//
// 不能"查出来再判断 user_id 是否相等"：那种写法一旦某天有人把判断挪进分支，
// IDOR 就悄悄回来了，而测试通常只覆盖 happy path。
func DetailByIDForUser(ctx context.Context, id, userID uint64, base, contentBase string) (*Detail, error) {
	if userID == 0 {
		return nil, nil
	}
	return detailByID(ctx, ScopeHot, id, userID, base, contentBase)
}

// detailByID 是详情查询的唯一实现（userID=0 表示不按用户过滤）。
func detailByID(ctx context.Context, scope string, id, userID uint64, base, contentBase string) (*Detail, error) {
	if id == 0 {
		return nil, nil
	}
	tbl := table(scope)
	var r struct {
		RawRow
		RequestDigest     string
		RawUsage          string
		UsageSemantic     string
		ImageSpec         string
		ImageRatio        string
		ImageSpecSource   string
		ImageQuality      string
		ImageN            int64
		AudioDurationSecs int64
		AudioChars        int64
		RerankDocs        int64
		VideoResolution   string
		VideoSeconds      int64
		// VideoSecondsSource 等列在两个表里都存在（archive 内嵌 Usage），
		// 所以这里可以一份 struct 通吃 hot/archive。
		VideoSecondsSource string
		RefImages          int64
		RefVideos          int64
		RefAudios          int64
		RefVideoSeconds    int64
		TierPrice          int64
		TierSource         string
		ChargeBeforeCap    int64
		CapReason          string
		Frozen             int64
		PricingSnapshot    []byte
	}
	cols := rawColumns + `, request_digest, raw_usage, usage_semantic,
		image_spec, image_ratio, image_spec_source, image_quality, image_n,
		audio_duration_secs, audio_chars, rerank_docs,
		video_resolution, video_seconds, video_seconds_source,
		ref_images, ref_videos, ref_audios, ref_video_seconds,
		tier_price, tier_source, charge_before_cap, cap_reason, frozen,
		pricing_snapshot`
	cond := " WHERE id = ?"
	args := []any{id}
	if userID > 0 {
		cond += " AND user_id = ?"
		args = append(args, userID)
	}
	if err := db.DB.WithContext(ctx).
		Raw("SELECT "+cols+" FROM "+tbl+cond, args...).Scan(&r).Error; err != nil {
		return nil, err
	}
	if r.ID == 0 {
		return nil, nil
	}
	d := &Detail{
		Item:               r.RawRow.toItem(),
		RequestDigest:      r.RequestDigest,
		RawUsage:           r.RawUsage,
		UsageSemantic:      r.UsageSemantic,
		ImageSpec:          r.ImageSpec,
		ImageRatio:         r.ImageRatio,
		ImageSpecSource:    r.ImageSpecSource,
		ImageQuality:       r.ImageQuality,
		ImageN:             r.ImageN,
		AudioDurationSecs:  r.AudioDurationSecs,
		AudioChars:         r.AudioChars,
		RerankDocs:         r.RerankDocs,
		VideoResolution:    r.VideoResolution,
		VideoSeconds:       r.VideoSeconds,
		VideoSecondsSource: r.VideoSecondsSource,
		RefImages:          r.RefImages,
		RefVideos:          r.RefVideos,
		RefAudios:          r.RefAudios,
		RefVideoSeconds:    r.RefVideoSeconds,
		TierPrice:          r.TierPrice,
		TierSource:         r.TierSource,
		ChargeBeforeCap:    r.ChargeBeforeCap,
		CapReason:          r.CapReason,
		Frozen:             r.Frozen,
	}
	if len(r.PricingSnapshot) > 0 {
		d.PricingSnapshot = json.RawMessage(r.PricingSnapshot)
		// 计费方式在**清空快照之前**派生：门户看不到快照，
		// 但"按什么算"必须能解释，否则金额是个无字天书。
		d.BillingMode, d.Currency = billingFacts(r.PricingSnapshot)
	}
	d.Username = names(ctx, "users", "username", []uint64{r.UserID})[r.UserID]
	d.KeyName = KeyNames(ctx, []uint64{r.KeyID})[r.KeyID]
	d.ChannelName = names(ctx, "channels", "name", []uint64{r.ChannelID})[r.ChannelID]
	// 详情与列表同源："列表有应用、点进去没有"是这类补名最容易漏的一处。
	if refs, err := appref.RefsOfKeys(ctx, db.DB, []uint64{r.KeyID}); err == nil {
		if ref, ok := refs[r.KeyID]; ok {
			d.AppID, d.AppName = ref.ID, ref.Name
		}
	}
	// 详情与列表走同一份解析（一行也调 Resolve）：这里手拼 token 就会出现
	// "列表有图标、点进去没有"——而详情页恰恰是最需要认出模型的地方。
	icons := iconindex.Resolve(ctx, []string{r.Model}, []uint64{r.ChannelID})
	d.ModelIconURL = iconref.URL(base, icons.Model(r.Model))
	d.ChannelIconURL = iconref.URL(base, icons.Channel(r.ChannelID))

	if io, err := ioOf(ctx, id); err == nil {
		d.IO = io
	}
	if ref, rawErr, err := taskViewOf(ctx, r.TaskID, contentBase, taskview.ViewUsage{
		Images: r.ImageN, Seconds: r.VideoSeconds, RefImages: r.RefImages,
	}); err == nil {
		d.Task, d.TaskErrorMsg = ref, rawErr
		// 任务对象的 id 就是对外号（taskview 只下发公开号），详情行跟着同源，
		// 不再单独查一次 tasks。
		if ref != nil {
			d.TaskPublicID = ref.ID
		}
	}
	// 没有报文行时用 tasks 兜底：让 C1-R3 之前的历史异步记录也能看到请求参数，
	// 否则那些记录在详情页永远显示"未采集"，用户会以为新功能坏了。
	if d.IO == nil {
		d.IO = taskFallbackIO(ctx, r.TaskID)
	}
	return d, nil
}
