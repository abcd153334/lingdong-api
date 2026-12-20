package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/pkg/syncwait"
	"lingdong-api/internal/pkg/taskstate"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/billing"
)

// 本文件是 Grsai 的**图像子协议层**：尺寸翻译、出站白名单重建、同步图像桥接、任务状态解析。
//
// 三条边界（改动前先读）：
//  1. **不新建像素表**。档位 + 画幅 → 像素的唯一真相源是 `apidoc.GPTImageTierPixels`
//     （对外文档那张表也由它渲染）。适配器只做分派：档位走表换算，像素 / 比例 / auto 原样。
//  2. **同步桥接不落平台产物表**。OpenAI 契约里的 url 本来就是临时链接，调用方应当立即下载；
//     落库与转存是异步任务链路的职责，两者不混。
//  3. **等待有硬上限**（默认 780s < 入口 nginx 的 960s）：到点必须放弃并全额释放预扣，
//     不能让一个 HTTP 请求无限挂着，也不能让代理先断（用户会拿到 504 HTML）。

const (
	// grsaiSyncImageDefaultWait 是同步等待的默认上限。
	//
	// 取值与 duomi 同一个理由：gpt-image 单张实测 540s，780s 给 1.44 倍余量；
	// **必须小于 nginx 的 proxy_read_timeout（入口模板 960s）**，否则代理先断，
	// 应用这边即使算出结果也写不出去。
	grsaiSyncImageDefaultWait = 780 * time.Second
	// grsaiSyncImageMinWait 是环境变量覆盖的合法下限（只挡 0 与负数）。
	grsaiSyncImageMinWait = 1 * time.Second
	// grsaiSyncImageMaxWait 是环境变量覆盖的合法上限（必须小于 nginx 的 960s）。
	grsaiSyncImageMaxWait = 900 * time.Second
	// grsaiSyncImagePollMin/Max 是轮询间隔的起止值（指数退避）。
	grsaiSyncImagePollMin = 1 * time.Second
	grsaiSyncImagePollMax = 5 * time.Second
	// grsaiSyncImagePollErrMax 是「查询本身连续失败」的容忍次数。
	//
	// 单次查询超时 / 5xx 不能立刻判死：上游任务还在跑，判死等于把已付费的图丢掉。
	grsaiSyncImagePollErrMax = 5
)

// grsaiImageLocalOnly 是图像出站时必须丢弃的键：平台已消费 / 已翻译。
//
// 不装「上游不认的业务键」：`quality` / `background` / `outputFormat` / `seed`
// 由 ForwardUnmapped 原样透传，收不收由上游回答（平台的职责是翻译尺寸，不是替它判定）。
var grsaiImageLocalOnly = []string{
	"model", "prompt",
	"size", "image_size", "resolution", "aspect_ratio", "ratio",
	"image", "images", "image_urls",
	"mask", "mask_url",
	// n：上游一次只出一张，且不认这个键。标准客户端默认带 n=1，
	// 原样透传会让**全部**出图请求 400；丢弃后语义等价（一次一张、按实际交付结算）。
	"n",
	"response_format",
	"seconds", "duration", "input_reference",
	"content", "metadata",
}

// grsaiImageSizeOf 从请求体解析尺寸（异步链路用；同步链路只认网关注入的 ImageSize）。
//
// 二次解析不是为了替代网关：异步提交没有 `RelayRequest.ImageSize`（它只挂在同步链路上），
// 而两条链路必须用**同一个** `billing.ParseImageSize` 解析，否则会出现
// 「同步按 2K 收、异步按 1K 收」这种账单级分叉。
func grsaiImageSizeOf(body *grsaiBody) billing.ImageSize {
	return billing.ParseImageSize(billing.ImageDecl{
		Size:        grsaiSizeText(body.Size),
		ImageSize:   grsaiSizeText(body.ImageSize),
		Resolution:  body.Resolution,
		AspectRatio: firstNonEmptyStr(body.AspectRatio, body.Ratio),
	})
}

// grsaiSizeText 把尺寸字段的原始 JSON 值读成**字符串**（ParseImageSize 的入参形态）。
//
// 必须是解码后的值而不是 JSON 原文：`"1K"` 带引号传给 ParseImageSize 会被当成
// 「认不出的写法」，于是档位换算整条失效、上游收到一个字面量 `"1K"`。
// 非字符串（数字 / 对象）退回原文，由 ParseImageSize 归到 "other" 后原样下发 ——
// 本地把它当"没写"会让用户写的尺寸静默失效。
func grsaiSizeText(raw json.RawMessage) string {
	if isJSONAbsent(raw) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(string(raw))
}

// grsaiImageAspect 把平台尺寸归一结果翻成上游的 `aspectRatio`。
//
// 分派按**语义来源**（billing.ImageSize.Source）而不是按字段名：
//   - 档位（1K/2K/4K）→ 用 `apidoc.GPTImagePixelFor` 换算成像素（画幅缺省 1:1）；
//   - 像素 / 比例 / auto / 上游私有写法 → 原文透传，由上游判定。
//
// 为什么必须翻译档位而不是原样发 `"2K"`：上游只认比例或"宽x高"，发档位词会换回一句
// 与用户意图无关的 400；为什么不能"翻译不出来就发原文"：那等于把一个必然 400 的请求
// 推给上游，而真正的原因（这个画幅没有这一档）只有平台知道。
func grsaiImageAspect(im billing.ImageSize) (string, error) {
	if im.Source != billing.ImageSizeSourceTier {
		return strings.TrimSpace(im.Raw), nil
	}
	tier := strings.ToUpper(strings.TrimSpace(im.DeclaredTier))
	if tier == "" {
		return strings.TrimSpace(im.Raw), nil
	}
	ratio := strings.TrimSpace(im.Ratio)
	if ratio == "" {
		// 画幅缺省 1:1（与上游不传尺寸时的默认出图一致）。
		ratio = "1:1"
	}
	px, tiers, ok := apidoc.GPTImagePixelFor(tier, ratio)
	if ok {
		return px, nil
	}
	if len(tiers) > 0 {
		return "", &relay.CallerParamError{Msg: fmt.Sprintf(
			"画幅 %s 没有 %s 档：该画幅只提供 %s，请改档位或换画幅",
			ratio, im.DeclaredTier, strings.Join(tiers, " / "))}
	}
	return "", &relay.CallerParamError{Msg: fmt.Sprintf(
		"画幅 %s 不在支持列表里：可用画幅为 %s（也可以直接写像素，如 1024x1024）",
		ratio, strings.Join(apidoc.GPTImageRatios(), "、"))}
}

// grsaiImageURLs 取参考图直链（`image` 是平台字段，`images` 是上游原生写法）。
//
// 两个写法都收：平台把 `image_urls` 折成了 `image`，但直接照官方文档写 `images`
// 的客户端同样会被接受 —— 静默丢弃它们等于「用户传了参考图、上游只做了文生图」。
func grsaiImageURLs(body *grsaiBody) ([]string, error) {
	var out []string
	if !isJSONAbsent(body.Image) {
		var one string
		if err := json.Unmarshal(body.Image, &one); err == nil {
			if strings.TrimSpace(one) != "" {
				u, uerr := grsaiPublicURL(one, "image")
				if uerr != nil {
					return nil, uerr
				}
				out = append(out, u)
			}
		} else {
			var arr []string
			if err := json.Unmarshal(body.Image, &arr); err != nil {
				logRefFieldShape("image", body.Image)
				return nil, &relay.CallerParamError{Msg: "image 必须是字符串或字符串数组（公网直链）"}
			}
			urls, uerr := grsaiRefURLs(arr, 0, "image")
			if uerr != nil {
				return nil, uerr
			}
			out = append(out, urls...)
		}
	}
	if !isJSONAbsent(body.Images) {
		var arr []string
		if err := json.Unmarshal(body.Images, &arr); err != nil {
			return nil, &relay.CallerParamError{Msg: "images 必须是字符串数组（公网直链）"}
		}
		urls, uerr := grsaiRefURLs(arr, 0, "images")
		if uerr != nil {
			return nil, uerr
		}
		seen := make(map[string]bool, len(out))
		for _, u := range out {
			seen[u] = true
		}
		for _, u := range urls {
			if !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	return out, nil
}

// grsaiMaskOf 返回本次出站要用的蒙版直链（平台字段名恒为 `mask_url`）。
//
// 入站存在两个写法：正式的 `mask_url`，以及按官方 SDK 惯性写下的 `mask`。
// 两者归一成同一个值，出站**只发 mask_url**：调用方在出站报文里看到的永远是自己写的
// 那个平台字段，不会凭空多出一个 mask。
func grsaiMaskOf(body *grsaiBody) (string, error) {
	if v := strings.TrimSpace(body.MaskURL); v != "" {
		return grsaiPublicURL(v, "mask_url")
	}
	if raw := grsaiRawOf(body.raw, "mask"); !isJSONAbsent(raw) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", &relay.CallerParamError{Msg: "mask 必须是字符串（公网直链）"}
		}
		if strings.TrimSpace(s) != "" {
			return grsaiPublicURL(s, "mask")
		}
	}
	return "", nil
}

// grsaiBuildImagePayload 把平台请求体重建成上游图像报文（白名单 + 原生键透传）。
func grsaiBuildImagePayload(body *grsaiBody, upstream string, im billing.ImageSize) (map[string]any, error) {
	prompt := strings.TrimSpace(body.Prompt)
	if prompt == "" {
		return nil, &relay.CallerParamError{Msg: "缺少 prompt（画面描述必填）"}
	}
	if n := utf8.RuneCountInString(prompt); n > apidoc.GPTImagePromptMaxRunes {
		return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
			"prompt 超过 %d 字符上限（当前 %d）", apidoc.GPTImagePromptMaxRunes, n)}
	}

	payload := map[string]any{
		"model":  upstream,
		"prompt": prompt,
		// replyType 恒为 async：json 是阻塞到出结果（单张实测 540s），stream 本平台不消费。
		"replyType": "async",
	}
	aspect, err := grsaiImageAspect(im)
	if err != nil {
		return nil, err
	}
	if aspect != "" {
		payload["aspectRatio"] = aspect
	}
	urls, err := grsaiImageURLs(body)
	if err != nil {
		return nil, err
	}
	if len(urls) > 0 {
		payload["images"] = urls
	}
	mask, err := grsaiMaskOf(body)
	if err != nil {
		return nil, err
	}
	if mask != "" {
		payload["mask_url"] = mask
	}

	relay.ForwardUnmapped(payload, body.raw, grsaiImageLocalOnly...)
	return payload, nil
}

// grsaiBuildNanoImagePayload 重建 Nano Banana 系列的上游图像报文。
//
// 与 gpt-image 的差异（协议必须分开的原因）：
//   - 尺寸是 `imageSize`（1K/2K/4K）与 `aspectRatio`（比例/auto）两个独立字段，
//     不是把档位+画幅换算成像素塞进 aspectRatio；
//   - 参考图走 `images[]`（复用统一公网直链校验，拒 data:）；
//   - 文档没有 mask，带蒙版必须明确报错而不是静默丢弃。
func grsaiBuildNanoImagePayload(body *grsaiBody, upstream string, im billing.ImageSize) (map[string]any, error) {
	prompt := strings.TrimSpace(body.Prompt)
	if prompt == "" {
		return nil, &relay.CallerParamError{Msg: "缺少 prompt（画面描述必填）"}
	}
	if n := utf8.RuneCountInString(prompt); n > apidoc.NanoPromptMaxRunes {
		return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
			"prompt 超过 %d 字符上限（当前 %d）", apidoc.NanoPromptMaxRunes, n)}
	}

	payload := map[string]any{
		"model":     upstream,
		"prompt":    prompt,
		"replyType": "async",
	}
	if size := nanoImageSizeOf(im); size != "" {
		payload["imageSize"] = size
	}
	if aspect := grsaiNanoAspect(im, body); aspect != "" {
		payload["aspectRatio"] = aspect
	}
	urls, err := grsaiImageURLs(body)
	if err != nil {
		return nil, err
	}
	if len(urls) > 0 {
		payload["images"] = urls
	}
	mask, err := grsaiMaskOf(body)
	if err != nil {
		return nil, err
	}
	if mask != "" {
		return nil, &relay.CallerParamError{Msg: "Nano Banana 系列不支持蒙版（mask_url / mask）"}
	}

	relay.ForwardUnmapped(payload, body.raw, grsaiImageLocalOnly...)
	return payload, nil
}

// grsaiNanoAspect 取 Nano Banana 要下发的 aspectRatio（空 = 不下发，沿用上游默认 auto）。
//
// 平台把 aspect_ratio 解析进 im.Ratio；显式写 auto 时 Ratio 为空，需要从原文补回，
// 否则用户明确要求的 auto 会被当成“没写”。
func grsaiNanoAspect(im billing.ImageSize, body *grsaiBody) string {
	if v := strings.TrimSpace(im.Ratio); v != "" {
		return v
	}
	for _, raw := range []string{body.AspectRatio, body.Ratio} {
		if strings.EqualFold(strings.TrimSpace(raw), "auto") {
			return "auto"
		}
	}
	return ""
}

// ---------------------------------------------------------------- 同步桥

// grsaiForwardImage 是 generations / edits 的共同桥接入口。
//
// edit=true 表示这是 /v1/images/edits（必须有参考图）：没有参考图时不能悄悄退化成
// 文生图，否则调用方会拿到一张与输入无关的新图，还以为编辑生效了。
func grsaiForwardImage(ctx context.Context, cfg *relay.ChannelConfig, req *relay.RelayRequest, edit bool) (*relay.RawResponse, error) {
	if cfg == nil {
		return nil, grsaiCfgErr("channel", "渠道配置为空")
	}
	// 配置脏了必须在组装请求之前失败：按默认配置出网等于用错误的路径/鉴权跑生产。
	if cfg.OptionsErr != nil {
		return nil, cfg.OptionsErr
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, grsaiCfgErr("keys", "渠道未配置密钥")
	}
	opts, err := parseGrsaiOptions(cfg.Options)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, &relay.CallerParamError{Msg: "请求体为空"}
	}
	var in grsaiBody
	if err := json.Unmarshal(req.Body, &in); err != nil {
		return nil, &relay.CallerParamError{Msg: "请求体不是合法的 JSON 对象"}
	}
	in.raw = req.Body

	profile, modelID, err := grsaiResolveProfile(opts, req.ModelID, in.Model)
	if err != nil {
		return nil, err
	}
	if profile.Protocol != grsaiProtoImage && profile.Protocol != grsaiProtoImageNano {
		return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
			"模型 %s 不是图像模型（协议 %s），不能通过 /v1/images/* 调用", modelID, profile.Protocol)}
	}
	upstream := strings.TrimSpace(req.Model)
	if upstream == "" {
		upstream = profile.Upstream
	}
	if upstream == "" {
		return nil, grsaiCfgErr("upstream_model", fmt.Sprintf(
			"模型 %s 未配置上游模型名：请在「模型 → 绑定」里填写 upstream_model（绑定优先于内置档案）", modelID))
	}

	// 尺寸只认网关注入的归一结果（`imageSizeFor` 对图片端点恒非 nil）。
	// 适配器不读 in 里的尺寸：读一次就是第二份真相源。
	var im billing.ImageSize
	if req.ImageSize != nil {
		im = *req.ImageSize
	} else {
		im = grsaiImageSizeOf(&in)
	}
	var payload map[string]any
	if profile.Protocol == grsaiProtoImageNano {
		payload, err = grsaiBuildNanoImagePayload(&in, upstream, im)
	} else {
		payload, err = grsaiBuildImagePayload(&in, upstream, im)
	}
	if err != nil {
		return nil, err
	}
	if edit {
		// edits 的语义是「改图」：payload 里没有 images 说明用户根本没给参考图。
		if _, has := payload["images"]; !has {
			return nil, &relay.CallerParamError{Msg: "该端点必须提供参考图（image / 文件上传）"}
		}
	}

	buf, err := grsaiSubmit(ctx, cfg, opts, payload)
	if err != nil {
		return nil, err
	}
	taskID, err := grsaiTaskIDOf(buf)
	if err != nil {
		return nil, err
	}
	status, err := grsaiWaitImageTask(ctx, cfg, opts, taskID)
	if err != nil {
		return nil, err
	}
	return openAIImageResponseOf(ctx, status, in.ResponseFormat, modelID)
}

// grsaiWaitImageTask 轮询图像任务到终态。
//
// 返回 error 的三种来源必须分清（下游按类型决定 HTTP 状态与渠道归因）：
//   - ctx 取消 → 直接用 ctx.Err()，dispatch 按「客户端断开」处理（499）；
//   - 等待超时 → relay.SyncWaitTimeoutError（504 + 全额释放）；
//   - 上游任务失败 → relay.TaskFailure（审核类给 CallerParamError 400，其余普通错误 502）。
func grsaiWaitImageTask(ctx context.Context, cfg *relay.ChannelConfig, opts *grsaiOptions, id string) (*relay.TaskStatus, error) {
	var last *relay.TaskStatus
	st, err := syncwait.Wait(ctx, syncwait.Options{
		Wait:         grsaiSyncImageWait(),
		Interval:     grsaiSyncImagePollMin,
		MaxInterval:  grsaiSyncImagePollMax,
		ErrStreakMax: grsaiSyncImagePollErrMax,
	}, syncwait.Hooks{
		Timeout: func(waited time.Duration, taskID string) error {
			return &relay.SyncWaitTimeoutError{Waited: waited, Detail: "上游任务号 " + taskID, TaskID: taskID}
		},
		Abandoned: func(waited, limit time.Duration, taskID string, cause error) error {
			return &relay.SyncAbandonedError{TaskID: taskID, Waited: waited, WaitLimit: limit, Err: cause}
		},
	}, id, func(ctx context.Context) (syncwait.State, error) {
		cur, perr := grsaiPollOnce(ctx, cfg, opts, id)
		if perr != nil {
			// 解析失败按「查询失败」计数：上游在 200 里返回一段代理错误页是常见现象，
			// 立刻判死会把已经出好的图丢掉。
			return syncwait.State{}, perr
		}
		last = cur
		return syncwait.State{Status: cur.Status, Detail: cur.Error}, nil
	})
	if err != nil {
		return nil, err
	}
	if st.Status == taskstate.Failed {
		return nil, relay.TaskFailure(st.Detail, id)
	}
	if last == nil {
		return nil, fmt.Errorf("上游任务 %s 轮询成功但缺少状态快照", id)
	}
	// 上游说成功但一个产物都没有 = 上游违约。判成功会让用户白付钱。
	if len(last.ResultURLs) == 0 && last.ResultText == "" {
		return nil, fmt.Errorf("上游任务已完成但没有返回任何产物（任务号 %s）", id)
	}
	return last, nil
}

// grsaiSyncImageWait 返回同步等待上限（可由环境变量覆盖，便于压测 / 应急）。
//
// 只夹**上限**：运维把 86400 写进环境变量时若原样生效，一个请求会占住连接与冻结额度
// 一整天（而 nginx 早在 960s 就断了），表现得像"额度不释放"的服务端故障。
func grsaiSyncImageWait() time.Duration {
	raw := strings.TrimSpace(os.Getenv("LD_GRSAI_SYNC_IMAGE_WAIT_SEC"))
	if raw == "" {
		return grsaiSyncImageDefaultWait
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return grsaiSyncImageDefaultWait
	}
	d := time.Duration(n) * time.Second
	if d < grsaiSyncImageMinWait {
		return grsaiSyncImageMinWait
	}
	if d > grsaiSyncImageMaxWait {
		return grsaiSyncImageMaxWait
	}
	return d
}

// ---------------------------------------------------------------- 任务状态

// grsaiPollOnce 查一次任务状态（同步桥与状态解析共用）。
func grsaiPollOnce(ctx context.Context, cfg *relay.ChannelConfig, opts *grsaiOptions, id string) (*relay.TaskStatus, error) {
	path := opts.paths["result"]
	if path == "" {
		path = grsaiResultPath
	}
	buf, err := grsaiDo(ctx, cfg, opts.authPrefix, http.MethodGet, path+"?id="+id, nil)
	if err != nil {
		return nil, err
	}
	return grsaiParseTask(buf)
}

// grsaiParseTask 把查询响应折成平台任务状态。
//
// 状态词只有四个：running / succeeded / failed / violation。
// `violation` 是**终态**且属于内容审核拒绝，必须与 `failed` 一样收敛成 failed，
// 但文案要带上「违规」二字 —— 否则下游归因只能靠关键词碰运气，
// 而它的处置完全不同（调用方的锅 vs 上游故障，前者不该记渠道健康度）。
func grsaiParseTask(buf []byte) (*relay.TaskStatus, error) {
	var doc struct {
		ID       json.RawMessage   `json:"id"`
		Status   string            `json:"status"`
		Results  []json.RawMessage `json:"results"`
		Progress int               `json:"progress"`
		Error    json.RawMessage   `json:"error"`
	}
	if err := json.Unmarshal(buf, &doc); err != nil {
		return nil, fmt.Errorf("解析任务状态失败：响应不是合法 JSON（%s）", snippet(buf))
	}
	raw := strings.ToLower(strings.TrimSpace(doc.Status))

	st := &relay.TaskStatus{Progress: doc.Progress, RawStatus: doc.Status}
	switch raw {
	case "succeeded", "success", "completed":
		st.Status = taskstate.Succeeded
		st.StatusMatched = true
	case "failed":
		st.Status = taskstate.Failed
		st.StatusMatched = true
	case "violation":
		// 内容审核拒绝：终态，且是调用方的问题。
		st.Status = taskstate.Failed
		st.StatusMatched = true
		reason := errTextFromValue(doc.Error)
		if reason == "" {
			st.Error = "内容审核未通过（violation）"
		} else {
			st.Error = "内容审核未通过（violation）：" + reason
		}
	case "running", "processing", "in_progress", "generating":
		st.Status = taskstate.Running
		st.StatusMatched = true
	case "queued", "pending", "waiting":
		st.Status = taskstate.Queued
		st.StatusMatched = true
	default:
		// 不认识的词：按 running 等（钱已冻结、上游可能真在跑），但必须能被看见 ——
		// 静默归一会让「上游加了新状态词」表现成任务一直跑到 deadline。
		st.Status = taskstate.Running
		st.StatusMatched = false
	}
	if st.Status == taskstate.Failed && st.Error == "" {
		st.Error = errTextFromValue(doc.Error)
	}

	for _, rawURL := range doc.Results {
		var obj struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(rawURL, &obj) == nil && strings.TrimSpace(obj.URL) != "" {
			st.ResultURLs = append(st.ResultURLs, strings.TrimSpace(obj.URL))
			continue
		}
		// 少数任务把 results 写成纯字符串数组：宽容读取，不因此判失败。
		var s string
		if json.Unmarshal(rawURL, &s) == nil && strings.TrimSpace(s) != "" {
			st.ResultURLs = append(st.ResultURLs, strings.TrimSpace(s))
		}
	}

	// usage 是**上游自报的实际用量**：视频按秒计费时它比请求参数更可信
	// （上游会自动续长 / 按档取整）。原文整段留证，解析字段只作计费输入。
	var usage struct {
		InputVideoDuration float64 `json:"input_video_duration"`
		InputImageCount    int64   `json:"input_image_count"`
		Duration           float64 `json:"duration"`
		Resolution         string  `json:"resolution"`
	}
	var envelope struct {
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(buf, &envelope) == nil && len(envelope.Usage) > 0 {
		if json.Unmarshal(envelope.Usage, &usage) == nil {
			st.Usage.OutputSeconds = usage.Duration
			st.Usage.InputSeconds = usage.InputVideoDuration
			st.Usage.ImageCount = usage.InputImageCount
		}
		st.Usage.SetRaw(envelope.Usage)
	}
	return st, nil
}
