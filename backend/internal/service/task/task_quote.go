package task

import (
	"context"
	"fmt"
	"strings"

	"lingdong-api/internal/db"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/pricing"
)

// pricedRequest 是异步请求「定价 + 契约校验 + 路由预检」的结果。
type pricedRequest struct {
	group      string
	snapshot   billing.Snapshot
	usage      billing.Usage
	amount     int64
	candidates []relay.Candidate
}

// priceAndRoute 是定价 + 契约校验 + 路由预检的唯一实现：提交与报价共用。
//
// syncExec=true 表示本次按同步端点执行（画布图片走 relay 同步链路），
// 路由能力预检按同步能力判定；false 保持原有的异步任务端点预检。
func priceAndRoute(
	ctx context.Context,
	cat *pricing.Snapshot,
	req *SubmitRequest,
	item *pricing.ModelItem,
	modality, rawGroup, endpointKey string,
	syncExec bool,
) (*pricedRequest, error) {
	group := strings.TrimSpace(rawGroup)
	if group == "" {
		group = "default"
	}
	snap := relay.BuildSnapshot(item, relay.GroupDiscountOf(cat, group))
	// 模态校验必须紧跟 BuildSnapshot：resolution_fixed 只在 spec_prices 原文里，
	// 而它决定冻结档位。放在 Estimate 之前，任何"按错档冻结"都不可能发生。
	// 模型能力只影响**冻结张数**（组图/图层），不用于拒绝参数：
	// 上游认不认由上游回答，但"要不要按 15 张冻结"是平台自己的钱，必须按能力算。
	// 能力唯一来源是 model_contracts；没有契约行时按无能力处理。
	caps, _ := contract.CapsForModel(db.DB, req.Model)
	if err := validateModality(req, snap, modality, caps); err != nil {
		return nil, err
	}
	// 模型级端点校验：端点唯一来源是 model_contracts.operations。
	// 契约缺失时保持旧行为放行（兼容历史模型）；契约存在但没声明该端点则拒绝，
	// 避免「拿作曲模型写词」被按作曲计费受理。
	if key := strings.TrimSpace(endpointKey); key != "" {
		if facts, ferr := contract.FactsOf(db.DB, req.Model); ferr == nil {
			if !contract.ModelSupportsEndpoint(facts.Operations, key) {
				return nil, fmt.Errorf("%w：模型 %s 不支持端点 %s", ErrInvalidParam, req.Model, key)
			}
		}
	}
	// 音乐按条计费：冻结期还不知道会交付几首，按上限占额度（2 首 / 歌词 1 篇）。
	// 不写这一条，usageOfRequest 的 ImageN 是 0 —— perClipCharge 会按 0 条算成免费，
	// 冻结额 0，余额闸门形同不存在。
	if modality == "music" && billing.IsPerClip(snap.SpecPrice) {
		req.Params.MusicClips = billing.MusicClipFreezeCount(snap.SpecPrice)
		if endpointKey == "audio/lyrics" {
			req.Params.MusicClips = 1
		}
	}
	// 参考视频按秒计费时，秒数必须在**冻结之前**拿到（否则冻结额与真实费用不符）。
	// 放在这里而不是 ParseSubmit：ParseSubmit 是纯函数、无 ctx、不出网。
	if err := probeRefVideos(ctx, req, snap); err != nil {
		return nil, err
	}
	usage := usageOfRequest(req)
	amount, perr := billing.Estimate(snap, 0, 0, usage)
	if perr != nil {
		return nil, perr
	}

	// 路由预检：候选为空必须在冻结前拦截（铁律：不建不可恢复的冻结）。
	candidates, err := relay.SelectCandidates(req.Model, group)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, ErrNoChannel
	}
	// 端点能力预检：候选渠道里至少要有一个承接该端点的执行方式，否则冻结后必然失败。
	// 放在冻结之前 —— 钱、任务行、出站尝试都不该为"注定无人承接"的请求发生。
	// 同步执行（画布图片）判同步能力；异步任务判异步端点能力，两者不可混用。
	if key := strings.TrimSpace(endpointKey); key != "" && !endpointCandidatesSupported(candidates, key, syncExec) {
		if syncExec {
			return nil, fmt.Errorf("%w：模型 %s 的渠道不支持同步端点 %s", ErrSyncUnsupported, req.Model, key)
		}
		return nil, fmt.Errorf("%w：模型 %s 的渠道只支持同步调用，请去掉 async 按同步请求",
			ErrAsyncUnsupported, req.Model)
	}
	return &pricedRequest{
		group: group, snapshot: snap, usage: usage, amount: amount, candidates: candidates,
	}, nil
}

// endpointCandidatesSupported 判断候选渠道里是否至少有一个承接该端点的调用方式。
//
// syncExec=true 按同步端点能力判定（如画布图片走同步执行）；
// syncExec=false 按异步任务端点能力判定。endpointKey 为空视为不需要端点预检。
func endpointCandidatesSupported(candidates []relay.Candidate, endpointKey string, syncExec bool) bool {
	key := strings.TrimSpace(endpointKey)
	if key == "" {
		return true
	}
	var kind relay.EndpointKind
	var kindOK bool
	if syncExec {
		kind, kindOK = relay.EndpointKindByPath(key)
	}
	for _, c := range candidates {
		if c.Channel == nil {
			continue
		}
		if syncExec {
			if kindOK && relay.SupportsEndpointOn(c.AdapterID, kind) {
				return true
			}
			continue
		}
		if relay.TaskEndpointSupported(c.AdapterID, key) {
			return true
		}
	}
	return false
}

// QuoteInput 是报价输入（不落库、不冻结）。
type QuoteInput struct {
	Model          string
	Body           []byte
	ExpectModality string
	EndpointKey    string
	Group          string
	// Sync 表示按同步端点执行（画布图片）；零值 false 保持异步任务预检。
	Sync bool
}

// QuoteResult 是异步请求的报价结果。
type QuoteResult struct {
	AmountMicro int64
	Snapshot    billing.Snapshot
	Modality    string
}

// QuoteAsync 为异步生成请求计算冻结金额与价格快照，复用 Submit 的完整口径。
func QuoteAsync(ctx context.Context, in QuoteInput) (*QuoteResult, error) {
	var (
		req *SubmitRequest
		err error
	)
	if strings.EqualFold(strings.TrimSpace(in.ExpectModality), "video") {
		req, err = ParseVideoSubmit(in.Body)
	} else {
		req, err = ParseSubmit(in.Body)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Model) == "" {
		req.Model = strings.TrimSpace(in.Model)
	}
	cat, err := pricing.Get()
	if err != nil {
		return nil, err
	}
	item := relay.FindModel(cat, req.Model)
	if item == nil || !item.Enabled {
		return nil, ErrModelNotFound
	}
	modality := item.Modality
	if modality == "" {
		modality = "video"
	}
	if want := strings.TrimSpace(in.ExpectModality); want != "" && modality != want {
		return nil, fmt.Errorf("%w：模型 %s 的模态是 %s，不能用于 %s 任务", ErrInvalidParam, req.Model, modality, want)
	}
	priced, err := priceAndRoute(ctx, cat, req, item, modality, in.Group, in.EndpointKey, in.Sync)
	if err != nil {
		return nil, err
	}
	return &QuoteResult{AmountMicro: priced.amount, Snapshot: priced.snapshot, Modality: modality}, nil
}
