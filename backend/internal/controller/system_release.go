package controller

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/releasecheck"
	"lingdong-api/internal/service/releaseupdate"
)

// agentModeReady 判断更新程序是否支持"下载/重启分两步"。
//
// 版本是脚本里的整数串（AGENT_VERSION）。解析失败按"不认识"处理：
// 一个连版本号都没有的 agent 不可能理解 prepare/apply。
func agentModeReady(a *model.ReleaseAgentState) bool {
	if a == nil {
		return false
	}
	n, err := strconv.Atoi(strings.TrimSpace(a.Version))
	return err == nil && n >= releaseupdate.AgentModeVersion
}

// releaseChecker 是版本检查的唯一实例（进程内 15s 冷却 + 进程内缓存）。
//
// 只有一个实例是**必须**的：如果每个请求 new 一个，冷却与缓存都失效，
// "点一下检查"就变成"对第三方站点发一次请求"。实例本身由 releasecheck 包持有，
// 因为后台定时任务（worker/release_check.go）也要往同一个缓存里写 ——
// 两边各持一份的话，定时任务抓到的"有新版本"在管理台上看不见。
var releaseChecker = releasecheck.Shared()

// requestIDRe 是前端一次性请求 ID 的形状（UUID 或同等随机串）。
var requestIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// agentOnlineWindow：心跳每 15s 一次，60s 没更新就是"没装/没起/挂了"。
const agentOnlineWindow = 60 * time.Second

// agentState 读取**本部署环境**对应的最新心跳。
//
// 心跳按 (executor, host) 多行存储，必须按 executor 过滤；只读 id=1 会把
// "另一台机器/历史主机名/dev 执行器"的旧行当成自己，造成永久 agent_offline。
func agentState(ctx context.Context, svc *releaseupdate.Service) (*model.ReleaseAgentState, error) {
	return svc.AgentState(ctx, releaseupdate.ExecutorForEnv(conf.EnvConfig().AppEnv))
}

// 更新按钮被禁用的原因由 releaseupdate.Evaluate 统一给出（Reason* 常量），
// 这里不再保留第二份字符串常量 —— 旧实现两处各写一遍，改一处就漂移。

// AdminReleaseGet 处理 GET /api/admin/system/release。
//
// 一次返回"当前版本 + 清单状态 + 更新程序状态 + 进行中的任务 + 在途任务数"：
// 弹窗需要它们同时出现（少一个就会出现"按钮灰着但不知道为什么"）。
// **不发起任何网络请求** —— 只读缓存；要刷新请调 POST .../check。
func AdminReleaseGet(c *gin.Context) {
	// 逐请求组装的实时状态，响应里没有 ETag / Last-Modified。不显式声明时，
	// 中间层可以对 200 GET 施加启发式新鲜度，把"排队中"多留一段时间 ——
	// 那正是这次要修的观感（更新完成了、界面还停在旧帧）。
	c.Header("Cache-Control", "no-store")
	payload, err := buildReleasePayload(c.Request.Context(), false)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, payload)
}

// AdminReleaseCheck 处理 POST /api/admin/system/release/check。
//
// 失败也是一种结果（error_kind），**永远 200**：把"抓不到清单"返回成 500 会让
// 前端只能显示"请求失败"，而真正需要告诉管理员的是"DNS 解析不了 / 不是 https"。
func AdminReleaseCheck(c *gin.Context) {
	payload, err := buildReleasePayload(c.Request.Context(), true)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, payload)
}

// AdminReleaseUpdate 处理 POST /api/admin/system/release/update。
//
// 兼容入口：行为与旧版一致（一次点击完成下载 + 重启）。新前端走
// /release/prepare → /release/apply 两段式；这个入口保留到 v2.4.0 供旧页面使用。
func AdminReleaseUpdate(c *gin.Context) { submitRelease(c, releaseupdate.ModeOneshot) }

// AdminReleasePrepare 处理 POST /api/admin/system/release/prepare。
// 只下载并校验镜像，结束在 staged；不备份、不切容器。
func AdminReleasePrepare(c *gin.Context) { submitRelease(c, releaseupdate.ModePrepare) }

func submitRelease(c *gin.Context, mode string) {
	var req struct {
		TargetTag string `json:"target_tag"`
		RequestID string `json:"request_id"`
		Force     bool   `json:"force"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	tag := strings.TrimSpace(req.TargetTag)
	if !releasecheck.ValidTag(tag) {
		response.FailDefMsg(c, errs.InvalidParam, "目标版本格式不合法（应为 vX.Y.Z）")
		return
	}
	if !requestIDRe.MatchString(req.RequestID) {
		response.FailDefMsg(c, errs.InvalidParam, "缺少可用的 request_id")
		return
	}

	svc := releaseupdate.New(db.DB)

	// 更新程序必须在线。
	//
	// 离线提交在旧实现里是"入队成功，60 秒后被 Sweep 判 agent_offline" —— 管理员
	// 看到的是"已提交，等待更新程序领取"，然后等一分钟得到一个失败。这条校验
	// 不能靠前端把按钮置灰：绕过界面直接 POST 一样会入队。force 也不绕过它 ——
	// 程序不在线，强制只等于强制失败。
	agent, err := agentState(c.Request.Context(), svc)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if agent == nil || time.Since(agent.SeenAt) >= agentOnlineWindow {
		if isDevLike() {
			response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
				"本地更新器不在运行：在仓库根执行 scripts/dev.ps1 即可（后端会自动拉起执行器），稍等几秒后重试")
		} else {
			response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
				"更新程序不在线（未安装或未启动）：在部署机执行 sudo bash deploy/ld.sh updater 后重试")
		}
		return
	}

	// 目标版本必须**严格高于**当前版本。
	//
	// 旧实现只拦 cmp < 0：同版本可以反复提交（每次都会重拉镜像、备份、重启一遍），
	// 而当前版本不是版本号（本地构建）时任何 tag 都放行 —— 那是最不该允许的场景。
	// 降级/重装仍留一条显式通道（force），但必须由人明确按一次。
	//
	// 本地构建（dev+短提交号）**没有可比较的版本号**：先后关系只能由执行器用 git 判定
	// （它能看祖先关系，后端看不到）。所以这里只做两件它做得了的事：
	//   1) commit 与清单一致 ⇒ 明确拒绝"重装同一份代码"；
	//   2) 身份不可信（既没注入、也没 buildinfo）⇒ 拒绝，因为这时连"跑的是什么"都不知道。
	id := CurrentIdentity()
	// 只读缓存，不出站：Status() 不抓清单，"点一下更新"不该顺带打一次第三方站点。
	st := releaseChecker.Status()
	sameCode := id.Commit != "" && st.Latest != nil && st.Latest.Tag == tag &&
		st.Latest.Commit != "" && strings.EqualFold(id.Commit, st.Latest.Commit)
	cmp, comparable := releasecheck.Compare(tag, id.Version)
	switch {
	case sameCode && !req.Force:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
			"当前运行的已经是这个版本（"+id.Version+"）；确定要重装请强制提交")
		return
	case id.Source == IdentitySourceNil:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
			"当前版本（"+id.Version+"）无法识别：这个二进制既没有注入版本号，也没有构建信息；请用正式发布的镜像")
		return
	case comparable && cmp == 0 && !req.Force:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
			"目标版本与当前版本相同（"+id.Version+"）；确定要重装请强制提交")
		return
	case comparable && cmp < 0 && !req.Force:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
			"目标版本低于当前版本（"+id.Version+"）；确定要降级请强制提交")
		return
	}

	job, err := svc.Submit(c.Request.Context(), releaseupdate.SubmitInput{
		RequestID:   req.RequestID,
		TargetTag:   tag,
		FromVersion: id.Version,
		AdminID:     c.GetUint64("user_id"),
		Force:       req.Force,
		Mode:        mode,
		// 投给**当前在线的那一类执行器**，并锁定它的主机：
		// 多副本/多开发机共库时，只有目标机领得到，不会互相抢。
		Executor:   releaseupdate.NormalizeExecutor(agent.Executor),
		TargetHost: agent.Host,
	})
	switch {
	case err == nil:
	case err == releaseupdate.ErrInProgress:
		response.FailDef(c, errs.ReleaseUpdateInProgress)
		return
	case err == releaseupdate.ErrFailedRecently:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
			"同一版本在 10 分钟内失败过；排查后如仍要重试请强制提交")
		return
	case err == releaseupdate.ErrManualRequired:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
			"上次更新停在需人工处理的状态（切换中断或数据已迁移）；确认服务已恢复后如仍要重试，请显式强制提交")
		return
	default:
		response.FailDef(c, errs.Internal)
		return
	}

	// 请求审计在**提交那一刻**就落库：随后容器会被替换，进程内留痕必丢。
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionReleaseUpdateRequest,
		"release_update", job.TargetTag, gin.H{
			"job_id": job.ID, "from_version": job.FromVersion, "force": req.Force,
		})

	response.OK(c, jobView(job))
}

// AdminReleaseApply 处理 POST /api/admin/system/release/apply。
//
// 把已暂存的那一行**原地**推进到 apply（见 releaseupdate.BeginApply）。不再新建任务：
// staged 自己占着唯一更新位，新建行会与唯一索引冲突。
func AdminReleaseApply(c *gin.Context) {
	var req struct {
		JobID uint64 `json:"job_id"`
		// ConfirmTag 是**二次确认**：必须逐字等于要安装的版本号。
		//
		// 为什么不是前端弹个"确定吗"：那种确认只需要再点一次，误点成本为零。
		// 要求手抄版本号，才能让"我要更新到 v2.4.1"这个意图被显式表达一次 ——
		// 更新会重启服务、跑迁移，值得多花五秒。
		ConfirmTag string `json:"confirm_tag"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.JobID == 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	svc := releaseupdate.New(db.DB)
	// 先读一眼暂存行做确认比对；BeginApply 仍会再做一次原子校验（防并发）。
	if staged, err := svc.Staged(c.Request.Context(), req.JobID); err == nil && staged != nil {
		if strings.TrimSpace(req.ConfirmTag) != staged.TargetTag {
			response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
				"请逐字输入目标版本号（"+staged.TargetTag+"）以确认重启更新")
			return
		}
	}
	job, err := svc.BeginApply(c.Request.Context(), req.JobID)
	switch {
	case err == nil:
	case err == releaseupdate.ErrNotStaged:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked,
			"没有可应用的暂存包（可能已被丢弃或已开始应用）")
		return
	default:
		response.FailDef(c, errs.Internal)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionReleaseUpdateRequest,
		"release_update", job.TargetTag, gin.H{"job_id": job.ID, "mode": releaseupdate.ModeApply})
	response.OK(c, jobView(job))
}

// AdminReleaseDiscard 处理 POST /api/admin/system/release/discard。
// 丢弃暂存：只落 cancelled，不涉及回滚（容器从未切换）。
func AdminReleaseDiscard(c *gin.Context) {
	var req struct {
		JobID uint64 `json:"job_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.JobID == 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	svc := releaseupdate.New(db.DB)
	err := svc.Discard(c.Request.Context(), req.JobID)
	switch {
	case err == nil:
	case err == releaseupdate.ErrNotStaged:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked, "没有可丢弃的暂存包")
		return
	default:
		response.FailDef(c, errs.Internal)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionReleaseUpdateRequest,
		"release_update", "", gin.H{"job_id": req.JobID, "mode": "discard"})
	response.OKMsg(c, "已丢弃暂存的更新包", gin.H{"job_id": req.JobID})
}

// AdminReleaseCurrent 处理 GET /api/admin/system/release/update/current。
//
// 前端用它 2s 轮询。**带惰性判死**：agent 挂了不会有人来写"失败"，
// 只能由读路径按心跳兜底（没有常驻循环，也没有定时任务）。
func AdminReleaseCurrent(c *gin.Context) {
	// 2s 轮询的进度端点，绝不能任何一层缓存：一次缓存命中就等于界面停在旧帧。
	c.Header("Cache-Control", "no-store")
	svc := releaseupdate.New(db.DB)
	active, last, err := svc.Current(c.Request.Context())
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out := gin.H{"server_time": time.Now().UTC().Format(time.RFC3339)}
	if active != nil {
		out["active"] = jobView(active)
		// 归一化进度跟 active 一起下发：前端 2 秒轮询这一条就够了，
		// 不必再按 status 自己换算（换算表放前端就是第二份真相）。
		if stage, pct := releaseupdate.ProgressOf(active); stage != "" {
			out["progress"] = gin.H{"stage": stage, "percent": pct}
		}
	} else {
		out["active"] = nil
	}
	if last != nil {
		out["last"] = jobView(last)
	} else {
		out["last"] = nil
	}
	response.OK(c, out)
}

// AdminReleaseCancel 处理 POST /api/admin/system/release/update/cancel。
//
// 只能取消 queued：进入执行之后"取消"意味着杀掉正在构建/切换的进程 —— 那是另一种事故。
// 没有这个端点时，一次误点 + agent 未装 = 全站 10 分钟不能再次提交（唯一索引占位）。
func AdminReleaseCancel(c *gin.Context) {
	var req struct {
		JobID uint64 `json:"job_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.JobID == 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	svc := releaseupdate.New(db.DB)
	err := svc.Cancel(c.Request.Context(), req.JobID)
	switch {
	case err == nil:
	case err == releaseupdate.ErrNotFound:
		response.FailDef(c, errs.ReleaseNotFound)
		return
	case err == releaseupdate.ErrNotCancellable:
		response.FailDefMsg(c, errs.ReleaseUpdateBlocked, "更新已开始执行，不能取消；如需中止请按运维手册处理")
		return
	default:
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"canceled": true})
}

// buildReleasePayload 组装 GET/CHECK 共用的响应。
//
// check=true 时先抓一次清单；false 只读缓存。两者共用一套组装逻辑，
// 避免"检查完的响应"与"刷新页面的响应"出现字段差异。
func buildReleasePayload(ctx context.Context, check bool) (gin.H, error) {
	var st releasecheck.Status
	if check {
		st = releaseChecker.Check(ctx, true)
	} else {
		st = releaseChecker.Status()
	}

	svc := releaseupdate.New(db.DB)
	active, last, err := svc.Current(ctx)
	if err != nil {
		return nil, err
	}
	agent, err := agentState(ctx, svc)
	if err != nil {
		return nil, err
	}
	running, err := svc.RunningTasks(ctx)
	if err != nil {
		return nil, err
	}

	manifest := gin.H{
		"configured": st.Configured,
		"url":        maskURL(releasecheck.ManifestURL()),
		"error_kind": st.ErrorKind,
		// custom 只说"用户有没有设过自己的源"，**不下发地址本身**：
		// 界面上的输入框是"覆盖官方源"用的，不该把官方地址回显成可编辑的值。
		"custom": releasecheck.CustomManifestURL() != "",
	}
	// 多源兜底必须可解释：管理员要能看出"这次到底是哪个源答的"。
	// 成功时它是命中的源；全失败时它是最后一个尝试的源（配合下面的 attempts 才完整）。
	if st.Source != "" {
		manifest["source"] = maskURL(st.Source)
	}
	if len(st.Attempts) > 0 {
		attempts := make([]gin.H, 0, len(st.Attempts))
		for _, a := range st.Attempts {
			item := gin.H{"url": maskURL(a.URL), "error_kind": a.ErrorKind}
			if a.HTTPStatus != 0 {
				item["http_status"] = a.HTTPStatus
			}
			attempts = append(attempts, item)
		}
		manifest["attempts"] = attempts
	}
	if !st.CheckedAt.IsZero() {
		manifest["checked_at"] = st.CheckedAt.Format(time.RFC3339)
		// age_sec 让界面能说"这是 5 小时前的结论"。缓存刻意不过期，
		// 但"多久以前"必须可见 —— 否则一次没跑成的检查会把旧版本永久留在页面上。
		manifest["age_sec"] = int64(st.Age().Seconds())
	}
	if st.HTTPStatus != 0 {
		manifest["http_status"] = st.HTTPStatus
	}

	// 水位：记录见过的最高版本，并识别"清单退版本"。
	// 写库失败只降级为"不检测回退"，不能让整页读取失败 —— 水位是加固项，不是主链路。
	regressed := false
	if st.Latest != nil {
		if hit, err := svc.ObserveLatest(ctx, st.Latest.Version, st.Latest.Commit); err == nil {
			regressed = hit
		}
	}
	if regressed {
		manifest["regressed"] = true
	}

	// 判定顺序：**先 commit，后版本号**。
	//
	// tag 只是别名，可以被移动/改名；commit 不会。同一个 tag 在两次发布里指向不同
	// 提交时，"版本号相同"会得出"已是最新"的错误结论。相反，本地构建（dev+短提交号）
	// 根本没有可比较的版本号，但只要 commit 与清单一致，"就是这一版"是确定的。
	//
	// 注意 commit **不相等并不等于"更新"**：本地可能领先清单若干个提交（开发者自己的
	// 工作）。所以 commit 不同时仍退回版本号比较；两者都不可比时才承认"判断不了"。
	id := CurrentIdentity()
	newer, comparable := false, false
	sameBuild := false
	if st.Latest != nil {
		switch {
		case id.Commit != "" && st.Latest.Commit != "" && strings.EqualFold(id.Commit, st.Latest.Commit):
			// 同一份代码：判定"无需更新"是对的，但界面上会并排显示两个不同的
			// 版本号（本地构建的 tag 自述落后于已构建的提交），用户无法判断要不要点。
			// 把它作为显式事实下发，让界面能解释这层关系，而不是改判定去触发无意义的重装。
			sameBuild = true
			comparable, newer = true, false
		default:
			newer, comparable = releasecheck.IsNewer(st.Latest.Version, id.Version)
		}
		manifest["latest"] = releaseView(st.Latest)
	} else if st.LastGood != nil {
		// 这次没抓到，但上次抓到过：版本行继续显示上次看到的版本，
		// 否则会退化成「v2.3.4 → —」，管理员读不出任何信息。
		// `latest_stale` 让界面能把它标注成"上次检查到的"，不冒充本次结论。
		manifest["latest"] = releaseView(st.LastGood)
		manifest["latest_stale"] = true
		if !st.LastGoodAt.IsZero() {
			manifest["latest_seen_at"] = st.LastGoodAt.Format(time.RFC3339)
		}
	}
	manifest["update_available"] = st.OK() && newer
	manifest["same_build"] = sameBuild
	// 清单抓到了，但当前版本不是版本号（本地 dev 构建）：这不是"没有更新"，
	// 是"判断不了"。必须能区分，否则会显示成"已是最新"。
	manifest["comparable"] = comparable

	// latestTag 用于判断"暂存的版本是否已被清单里的新版本取代"。
	var latestTag string

	agentOnline := agent != nil && time.Since(agent.SeenAt) < agentOnlineWindow
	// 兼容旧执行器：它们的节点心跳只在主循环刷新，长任务（构建/备份/切换）期间
	// 会超过 60s 不更新；此时任务自己的心跳仍然新鲜，说明执行器明确还活着。
	if !agentOnline && active != nil && active.LastHeartbeatAt != nil &&
		time.Since(*active.LastHeartbeatAt) < agentOnlineWindow {
		agentOnline = true
	}
	agentMode := agentModeReady(agent)
	agentView := gin.H{"online": agentOnline}
	if agent != nil {
		agentView["executor"] = releaseupdate.NormalizeExecutor(agent.Executor)
		agentView["host"] = agent.Host
		agentView["current_tag"] = agent.CurrentTag
		agentView["version"] = agent.Version
		// 执行器二进制自己的构建号（不是协议版本）：界面用它说明"旧在哪一版"。
		agentView["build_version"] = agent.BuildVersion
		agentView["seen_ago_sec"] = int64(time.Since(agent.SeenAt).Seconds())
	}
	// 太旧的更新程序不认识 prepare/apply：它会按老流程一路切到底。
	// 这个标记让界面能明确说"先去升级更新程序"，而不是让用户以为只下载了。
	agentView["outdated"] = agentOnline && !agentMode

	if st.Latest != nil {
		latestTag = st.Latest.Tag
	}

	// 阶段判定只有一个入口（releaseupdate.Evaluate）：这里的 reason、phase、
	// 进度与旧字段 `update.blocked_reason` 全部来自同一次判定，不各算一遍。
	// "有没有过一次成功的检查"必须显式传：进程内缓存只在**跑过 worker 的副本**上有值。
	// 不传的话，刚启动或非 leader 副本会一路掉到 idle「已是最新」——
	// 而这三种"不知道"恰好是最容易被误读成"不需要升级"的。
	checked := st.OK() || !st.LastGoodAt.IsZero()
	// 清单自己声明"正在发布"：镜像可能还没推完，既不是最新也不是可更新。
	publishing := st.Latest != nil && st.Latest.State == releasecheck.StatePublishing

	view := releaseupdate.Evaluate(releaseupdate.EvalInput{
		Configured:         st.Configured,
		ManifestErr:        st.ErrorKind != releasecheck.KindNone,
		ManifestRegressed:  regressed,
		Comparable:         comparable,
		AgentOnline:        agentOnline,
		AgentModeReady:     agentMode,
		UpdateAvailable:    st.OK() && newer,
		Active:             active,
		Last:               last,
		CurrentVersion:     id.Version,
		LatestTag:          latestTag,
		Checked:            checked,
		ManifestPublishing: publishing,
	})

	update := gin.H{
		"can_update":     view.Phase == releaseupdate.PhaseAvailable,
		"blocked_reason": view.Reason,
		"active_job":     nil,
		"last_job":       nil,
	}
	if active != nil {
		update["active_job"] = jobView(active)
	}
	if last != nil {
		update["last_job"] = jobView(last)
	}

	payload := gin.H{
		"current": gin.H{
			"version": id.Version,
			"commit":  id.Commit,
			"dirty":   id.Dirty,
			"node":    nodeName,
			"mode":    conf.EnvConfig().NodeMode,
			// env 让界面能说对"更新程序该去哪儿装"：生产是 ld.sh updater，
			// 本地是 scripts/dev.ps1（后端 supervise 会自动拉起 updater）。前端只按它选文案，不自己猜环境。
			"env": conf.EnvConfig().AppEnv,
		},
		"phase":         view.Phase,
		"agent":         agentView,
		"manifest":      manifest,
		"update":        update,
		"running_tasks": running,
	}
	if view.Stage != "" {
		payload["progress"] = gin.H{"stage": view.Stage, "percent": view.Percent,
			"indeterminate": view.Indeterminate}
	}
	// staged 只对"已就绪"有意义：tag 取自任务行（不是清单），stale 说明清单已有更新版本。
	if view.Phase == releaseupdate.PhaseReady && active != nil {
		staged := gin.H{"tag": active.TargetTag, "stale": view.Stale, "job_id": active.ID}
		if active.StagedAt != nil {
			staged["staged_at"] = active.StagedAt.UTC().Format(time.RFC3339)
		}
		payload["staged"] = staged
	}
	return payload, nil
}

// releaseView 是清单条目的对外形状。本次结果与上次成功结果共用它，
// 免得两处字段各写一份、以后加字段时只改了一边。
func releaseView(r *releasecheck.Release) gin.H {
	return gin.H{
		"version":      r.Version,
		"tag":          r.Tag,
		"published_at": r.PublishedAt,
		"notes":        r.Notes,
		"commit":       r.Commit,
		"url":          r.URL,
	}
}

// jobView 是任务对外的形状。时间统一 RFC3339（前端负责本地化与"多久之前"）。
//
// 不返回 request_id：它是幂等键，对展示没有意义，泄露出去只会让人以为可以重放。
func jobView(job *model.ReleaseUpdateJob) gin.H {
	out := gin.H{
		"id":         job.ID,
		"target_tag": job.TargetTag,
		"status":     job.Status,
		"step":       job.Step,
		"progress":   job.Progress,
		"message":    job.Message,
		// 备份路径：message 里"如需回退必须连带恢复备份"必须能落到具体文件，
		// 否则那句话是可执行的指令却给不出对象。
		"backup_path": job.BackupPath,
		"attempt":     job.Attempt,
	}
	if job.FailureCode != "" {
		out["failure_code"] = job.FailureCode
	}
	if job.RollbackResult != "" {
		out["rollback_result"] = job.RollbackResult
	}
	if job.AgentHost != "" {
		out["agent_host"] = job.AgentHost
	}
	if job.StartedAt != nil {
		out["started_at"] = job.StartedAt.UTC().Format(time.RFC3339)
	}
	if job.FinishedAt != nil {
		out["finished_at"] = job.FinishedAt.UTC().Format(time.RFC3339)
		// 失败现场只在终态下发：active 每次轮询都带会把响应撑大，也没有意义。
		if job.FailureDetail != "" {
			out["failure_detail"] = releaseupdate.ClipDetail(job.FailureDetail, 8000)
		}
	}
	out["requested_at"] = job.RequestedAt.UTC().Format(time.RFC3339)
	return out
}

// maskURL 去掉 query（列表地址可能带签名参数，不该出现在页面上与日志里）。
func maskURL(raw string) string {
	if raw == "" {
		return ""
	}
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		return raw[:i]
	}
	return raw
}
