package order

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/textx"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/payment"
)

// pendingTTLFor 按协议返回订单存活时长（W1）。
//
// Stripe 的 Checkout Session hosted 页有效期为 24 小时，但收款场景不需要那么长；
// 30 分钟足够用户完成海外信用卡支付，同时不会让「本地已关单、用户还能付」的窗口
// 拖太长。其它协议维持 5 分钟（二维码天然 5 分钟有效）。
func pendingTTLFor(protocol string) time.Duration {
	if payment.ParseProtocol(protocol) == payment.ProtocolStripe {
		return 30 * time.Minute
	}
	return pendingTTL
}

// Config 返回门户钱包页配置快照。
//
// userCap 传当前用户行的 balance_limit 原值（未设置时 0）。上限下发**生效值**
// 而不是全局值：前端用它预览「本次充值后是否超上限」，若下发全局值而该用户有
// 更严/更宽的个体覆盖，预览就会与后端校验分叉（明明能充却提示超限，或反过来）。
func Config(userCap int64) WalletConfig {
	return WalletConfig{
		CustomTopupEnabled: customTopupEnabled(),
		MinTopup:           minTopup(),
		BalanceLimit:       conf.BalanceLimitFor(userCap),
		Scale:              money.Scale,
		Currency:           conf.SiteCurrency(),
		CurrencySymbol:     conf.SiteCurrencySymbol(),
		CNYPerUSD:          conf.CnyPerUsd(),
	}
}

// Packages 返回启用中的套餐（含服务端复算的额度拆分）。
//
// 排序三列全 NOT NULL 且 id 唯一 → 全序，翻页与多实例一致，不会出现「同一页两次拉取顺序不同」。
// 不加缓存：单次是 idx_packages_portal 的覆盖索引扫描；加缓存就必须解决多实例失效广播，
// 而「停用后门户还展示」是事故级后果，收益为负。
//
// 套餐价是绝对值（分）且全库只有一个结算币种，因此不需要按币种过滤。
func (s *Service) Packages(ctx context.Context) ([]PackageView, error) {
	var rows []model.Package
	if err := s.db.WithContext(ctx).Where("enabled = ?", true).
		Order("sort_order ASC, price_cent ASC, id ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	items := make([]PackageView, 0, len(rows))
	for _, p := range rows {
		base, err := money.FromCents(p.PriceCent)
		if err != nil {
			// 单条脏数据（负价、越界）不能打死整个钱包页：跳过该档并留痕。
			logger.L().Warn("套餐金额非法，已跳过该档",
				zap.Uint64("package_id", p.ID), zap.Int64("price_cent", p.PriceCent), zap.Error(err))
			continue
		}
		credit, err := money.Sum(base, p.Bonus)
		if err != nil {
			logger.L().Warn("套餐到账金额超出范围，已跳过该档",
				zap.Uint64("package_id", p.ID), zap.Int64("bonus", p.Bonus), zap.Error(err))
			continue
		}
		items = append(items, PackageView{
			ID: p.ID, Name: p.Name, PriceCent: p.PriceCent,
			Base: base, Bonus: p.Bonus, Credited: credit,
			Badge: p.Badge,
		})
	}
	return items, nil
}

// Create 下单：套餐或自定义金额 → 先落库 → 再调上游取支付信息。
func (s *Service) Create(ctx context.Context, in CreateInput) (*CreateResult, error) {
	var subject string
	var amountCent, credit int64
	var packageID uint64

	if in.PackageID != 0 {
		var p model.Package
		if err := s.db.WithContext(ctx).First(&p, in.PackageID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, errs.NotFound
			}
			return nil, err
		}
		if !p.Enabled {
			// 停用 ≠ 不存在。回「资源不存在」会让点了旧卡片的用户以为站点坏了并反复重试；
			// 这条文案才是可执行的（刷新页面重新选一个）。
			return nil, errs.PackageUnavailable
		}
		// M4：套餐分支同样要有金额守卫。套餐价由运营配置，但 DB 手工改负价/超大价
		// 会让 credit 为负或 int64 溢出，绕过下单上限（自定义分支有守卫，套餐分支不能裸奔）。
		//
		// 「超过单笔硬上限」与「入账后超账户上限」**刻意不在这里判**：
		// 两条闸的唯一真相源都在 placeOrder（硬上限看 maxTopupCentHardCap，
		// 账户上限看 u.Quota+credit > balance_limit）。在 Create 里再判一遍
		// 会得到两种错误码指向同一个原因，前端无法据此给出可执行提示。
		if p.PriceCent <= 0 {
			return nil, errs.InvalidParam
		}
		amountCent = p.PriceCent
		base, convErr := money.FromCents(p.PriceCent)
		if convErr != nil {
			return nil, errs.InvalidParam
		}
		credit, convErr = money.Sum(base, p.Bonus)
		if convErr != nil {
			return nil, errs.AmountTooLarge
		}
		subject = payment.SanitizeTitle("充值-" + p.Name)
		packageID = p.ID
	} else {
		if !customTopupEnabled() {
			return nil, errs.CustomTopupDisabled
		}
		amt := in.Amount
		if amt <= 0 {
			return nil, errs.InvalidParam
		}
		if amt < minTopup() {
			return nil, errs.AmountBelowMin
		}
		// 微 → 分必须整除：支付渠道只认分，静默截断会让「订单金额」与「到账金额」
		// 出现无法解释的差额。用户输入 0.001 元这种就明确拒绝。
		cents, convErr := money.CentsOf(amt)
		if convErr != nil {
			return nil, errs.InvalidParam.WithMessage("充值金额最多保留两位小数")
		}
		amountCent = cents
		// 到账 = 实付（1:1，无倍率无刻度）。
		credit = amt
		subject = payment.SanitizeTitle("充值-自定义")
	}

	res, err := s.placeOrder(ctx, placeInput{
		userID: in.UserID, amountCent: amountCent, credit: credit,
		subject: subject, channelID: in.ChannelID, method: in.Method, packageID: packageID,
		appID: in.AppID, clientOrderNo: in.ClientOrderNo,
	})
	if err != nil && in.ClientOrderNo != "" && pgerr.IsUnique(err) {
		// 并发同号：uq_orders_client_no_v2 挡住了第二次插入。
		// 这不是错误 —— 调用方要回查原单，按它的状态返回（真幂等）。
		// 不转成哨兵的话，客户端会收到一个 500，然后**永远不知道该去查哪一单**。
		return nil, ErrClientOrderNoTaken
	}
	return res, err
}

// CreateForClient 是**对外开放面**的下单入口：Create + 幂等重放。
//
// 与 `Create` 的关系是"同一笔落单，两种响应契约"：首次调用与 `Create` 完全一致
// （同一套金额校验、同一套渠道路由、同一张订单表），只有 `ErrClientOrderNoTaken`
// 这一种失败被翻译成"回查原单"。
//
// 为什么必须在这一层做，而不是让 controller 接住 409 自己查：回查要按订单**状态**
// 分流（可付 / 已付 / 已过期 / 上游建单失败过），这套分流依赖
// `RetryPay`、`resultOf`、支付信息列语义 —— 全在 service 内部。放到 controller
// 就等于在 handler 里重新推导一遍"什么算可付"，两处判据必然漂移。
//
// 语义保证：只要 (user_id, app_id, client_order_no) 命中一行，本函数**一定**返回 200
// 与那一行的真实状态，不返回冲突错误。理由很实际 —— 调用方之所以重放，
// 是因为它没收到上一次的响应；此时再给它一个 409，它既不知道钱有没有出去，
// 也不知道该查哪一单。
//
// 入口先查同号订单再进入 Create：重放不能先经过额度/用户锁校验（原 pending 单
// 已计入在途额度，会被先拦成 BalanceLimitExceeded/TopupInProgress 而到不了唯一索引）。
func (s *Service) CreateForClient(ctx context.Context, in CreateInput) (*CreateResult, error) {
	// 入口先查同号订单：重放不能先走 Create 的额度/用户锁校验 ——
	// 原 pending 单已计入在途额度，重试同号会在到达唯一索引前先被
	// BalanceLimitExceeded/TopupInProgress 拦住，回放分支永远不可达。
	if in.ClientOrderNo != "" {
		replay, err := s.replayIfExists(ctx, in.UserID, in.AppID, in.ClientOrderNo)
		if err != nil {
			return nil, err
		}
		if replay != nil {
			return replay, nil
		}
	}
	res, err := s.Create(ctx, in)
	if err == nil {
		return res, nil
	}
	// 并发首次下单：两个请求都未查到同号，后到者在 Create 内可能撞唯一索引、
	// 被额度/锁拦下（先到者已落单）。只要同号订单现已存在，就回放它。
	if in.ClientOrderNo != "" &&
		(errors.Is(err, ErrClientOrderNoTaken) || errors.Is(err, errs.BalanceLimitExceeded) || errors.Is(err, errs.TopupInProgress)) {
		replay, rerr := s.replayIfExists(ctx, in.UserID, in.AppID, in.ClientOrderNo)
		if rerr != nil {
			return nil, rerr
		}
		if replay != nil {
			return replay, nil
		}
	}
	return nil, err
}

// replayIfExists 查幂等号对应的订单：存在则按状态回放，不存在返回 (nil, nil)。
func (s *Service) replayIfExists(ctx context.Context, userID, appID uint64, clientOrderNo string) (*CreateResult, error) {
	var n int64
	if err := s.db.WithContext(ctx).Model(&model.Order{}).
		Where("user_id = ? AND app_id = ? AND client_order_no = ?", userID, appID, clientOrderNo).
		Count(&n).Error; err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	return s.replayByClientOrderNo(ctx, userID, appID, clientOrderNo)
}

// replayByClientOrderNo 回查幂等号对应的原单，并按状态给出可继续推进的响应。
//
// 三条分支，覆盖了 pending 的全部子状态：
//
//	已有支付信息   -> 原样返回（pay_url/qr_ref 都还在，客户端可直接跳转）
//	无支付信息     -> 走 RetryPay（**不能**直接返回 resultOf：那会给出空 pay_url，
//	                 客户端拿着空链接既不跳转也不会再试，这笔钱就永远收不到）
//	非 pending     -> 返回真实状态（paid 说明已到账，expired 说明要换新单号）
//
// RetryPay 失败时不再上抛：订单客观存在且不可付，把 resultOf 返回去
// （status=pending、pay_error 有值、expires_in 可能为 0）比抛错更有用 ——
// 客户端据此能判断"该换新单号重下了"，而错误码做不到这一点。
func (s *Service) replayByClientOrderNo(ctx context.Context, userID, appID uint64, clientOrderNo string) (*CreateResult, error) {
	var o model.Order
	// app_id 必须参与回查：唯一索引已改成 (user_id, app_id, client_order_no)。
	// 少这一条时，应用 A 用一个应用 B 用过的幂等号下单会命中 B 的订单，
	// 把 B 的金额、状态与支付链接返回给 A。
	err := s.db.WithContext(ctx).
		Where("user_id = ? AND app_id = ? AND client_order_no = ?", userID, appID, clientOrderNo).
		First(&o).Error
	if err != nil {
		// 唯一冲突刚发生，行必然存在。走到这里说明它在本请求期间被物理删除
		// （本项目不提供删单），属于异常，按内部错误暴露而不是编一个"查无此单"。
		return nil, err
	}
	if o.Status != model.OrderPending {
		return resultOf(&o), nil
	}
	if o.PayURL == "" && o.QRRef == "" {
		if res, rerr := s.RetryPay(ctx, userID, o.ID); rerr == nil {
			return res, nil
		}
		// 重试失败：重读一次拿到本次写下的 pay_error / pay_attempts，
		// 否则返回的是重试**之前**的快照，客户端看到的失败原因会晚一轮。
		if derr := s.db.WithContext(ctx).First(&o, o.ID).Error; derr != nil {
			return nil, derr
		}
	}
	return resultOf(&o), nil
}

// Continue 过期订单续付：沿用原金额与到账额度新建订单（受 custom_topup_enabled 约束）。
func (s *Service) Continue(ctx context.Context, userID, orderID uint64) (*CreateResult, error) {
	var o model.Order
	if err := s.db.WithContext(ctx).First(&o, orderID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.OrderNotFound
		}
		return nil, err
	}
	if o.UserID != userID {
		return nil, errs.OrderNotFound
	}
	if o.Status != model.OrderExpired {
		return nil, errs.OrderNotPaid
	}
	// 仅自定义金额续付受 custom_topup_enabled 约束；套餐续付沿用原单金额/额度，
	// 不应被自定义充值开关拦截。
	if o.PackageID == 0 && !customTopupEnabled() {
		return nil, errs.CustomTopupDisabled
	}
	// 续付必须沿用**原单**的到账金额：它是下单时冻结的值，重算会让用户实付与
	// 到账对不上（尤其在下单后调过价的情况下）。
	subject := payment.SanitizeTitle("充值-续付")
	return s.placeOrder(ctx, placeInput{
		userID: userID, amountCent: o.AmountCent, credit: o.Credited,
		subject: subject, packageID: o.PackageID,
		// 归属跟随原订单：续付是同一笔充值的延续，账必须记在同一个应用下。
		appID: o.AppID,
		// 幂等号**不继承**：uq_orders_client_no_v2 是唯一索引，沿用原号必然 23505。
		// 而"续付"本身就是"我接受这是一笔新订单"，不需要幂等号。
		clientOrderNo: "",
	})
}

// placeOrder 是唯一的下单路径：额度校验 → 渠道解析 → 回调地址校验 → 并发锁 →
// **先落库** → 调上游 → 幂等回写支付信息。
func (s *Service) placeOrder(ctx context.Context, in placeInput) (*CreateResult, error) {
	// 金额/额度硬闸是**唯一**一处：Create 的三个分支（套餐、自定义、续付）都汇到这里。
	// 放在读库之前，坏入参不产生任何 DB 往返。
	//
	// 为什么必须判 amountCent<=0：入参是 float64，`1e300` 的 math.Round(x*100) 仍是有限
	// float，但 int64(...) 溢出成负数 —— 订单金额为负，而 `u.Quota+credit > cap`
	// 也会因负 credit 被绕过（负负相消）。额度侧同样只接受正数。
	if in.amountCent <= 0 || in.amountCent > maxTopupCentHardCap {
		return nil, errs.AmountTooLarge
	}
	if in.credit <= 0 {
		return nil, errs.InvalidParam
	}

	var u model.User
	if err := s.db.WithContext(ctx).First(&u, in.userID).Error; err != nil {
		return nil, err
	}
	if cap := conf.BalanceLimitFor(u.BalanceLimit); cap > 0 && u.Balance+in.credit > cap {
		return nil, errs.BalanceLimitExceeded
	}

	ch, method, err := resolveChannel(in.channelID, in.method)
	if err != nil {
		return nil, err
	}
	notifyURL, returnURL, err := payURLs(ctx, ch)
	if err != nil {
		return nil, err
	}

	release, ok := lockTopup(ctx, in.userID)
	if !ok {
		return nil, errs.TopupInProgress
	}
	defer release()

	// R3：Redis 锁内再用 FOR UPDATE 串行化重判上限。
	//
	// 前面的前置检查是「快速失败」（省一次上游调用），但它读的是非锁快照；
	// 并发下两笔请求可能同时通过前置检查。这里对 users 行加行锁重判，
	// 把「可能双过闸」收窄成「后到的一笔在行锁上被串行化、读到最新余额后拒绝」。
	// Redis 锁不可用时（SETNX 返回 err 也放行），这里就是唯一的兜底。
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("balance", "balance_limit").First(&locked, in.userID).Error; err != nil {
			return err
		}
		cap := conf.BalanceLimitFor(locked.BalanceLimit)
		if cap <= 0 {
			return nil // 0 = 不限制，省掉下面那次聚合
		}
		// **在途订单必须占额**：只算「当前余额 + 本单」的话，用户可以连下 N 笔
		// 各接近上限的订单再一起支付 —— 每一笔下单时都通过校验，支付回调时
		// 后面的全部因「到账将超出余额上限」转 need_manual：钱收了、额度不到账，
		// 只能人工一单单退。这不是理论风险，一次性开 N 个收银台页面就能复现。
		//
		// 窗口取 2 小时而不是 expire_at：expire_at 可能为 NULL（手工插单兜底），
		// 而关单 worker 每 5 分钟跑一次，正常 pending 寿命远小于 2 小时。
		// 超过 2 小时还挂着的单属于异常（worker 停了），不该永久锁死用户额度。
		// 只排除「已明确失败」的单（pay_error 非空）：它们不可支付，不该占用户额度；
		// 仍在创建中的单（pay_error 为空）必须继续占额，否则并发下单会绕开上限。
		var pending int64
		if err := tx.Model(&model.Order{}).
			Where("user_id = ? AND status = ? AND created_at > ? AND pay_error = ''",
				in.userID, model.OrderPending, time.Now().Add(-pendingOccupyWindow)).
			Select("COALESCE(SUM(credited), 0)").Scan(&pending).Error; err != nil {
			return err
		}
		if locked.Balance+pending+in.credit > cap {
			return errs.BalanceLimitExceeded
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// 一旦进入「落单 → 调上游 → 回写」，就必须把它做完：
	// 客户端断开/超时若沿用到这里的 ctx，回写支付信息与失败标记会失败，
	// 留下「上游已建单、本地无支付信息」的状态。WithoutCancel 保留 ctx 值
	// （clientIP/returnURL），并给出固定预算。
	jobCtx, cancelJob := context.WithTimeout(context.WithoutCancel(ctx), orderPlaceJobTimeout)
	defer cancelJob()

	outTradeNo := "LD" + ulid.New()
	// 单号契约：虎皮椒要求 ≤32 且仅 [0-9A-Za-z_-*]。LD+ULID = 28 位，全部合法。
	if len(outTradeNo) > 32 {
		return nil, fmt.Errorf("订单号超长: %s", outTradeNo)
	}

	now := time.Now()
	expireAt := now.Add(pendingTTLFor(ch.Protocol))
	o := model.Order{
		UserID: in.userID, OutTradeNo: outTradeNo,
		AmountCent: in.amountCent, Credited: in.credit,
		Currency: conf.SiteCurrency(), AppID: in.appID, ClientOrderNo: in.clientOrderNo,
		Status: model.OrderPending, PayChannel: payment.DisplayName(ch, method),
		PayChannelID: ch.ID, PayMethod: string(method), PayProtocol: ch.Protocol,
		Subject: in.subject, PackageID: in.packageID,
		ExpireAt: &expireAt,
	}
	// 先落库：上游建单成功而本地写库失败 = 丢钱；本地先落库最坏只是一个可被 TTL 收尾的 pending。
	if err := s.db.WithContext(jobCtx).Create(&o).Error; err != nil {
		return nil, err
	}
	// 订单级建单锁：与 RetryPay 共用，保证同一订单同一时刻只有一个上游建单请求。
	orderRelease, locked := lockOrderPayCreate(jobCtx, o.ID)
	if !locked {
		return nil, errs.TopupInProgress
	}
	defer orderRelease()

	res, createErr := payment.Create(jobCtx, ch, payment.CreateRequest{
		OutTradeNo: outTradeNo, AmountCent: in.amountCent, Method: method,
		// 下单透传币种：与订单落库的 Currency 同源（conf.SiteCurrency），
		// 保证 Stripe 按订单币种收款，避免「¥72 被按 $72 建单」的 7.2 倍错位。
		Currency: o.Currency,
		Subject:  in.subject, NotifyURL: notifyURL, ReturnURL: returnURL,
		ClientIP: clientIPOf(jobCtx), Attach: strconv.FormatUint(o.ID, 10),
		// 传**绝对时间**而不是「now+TTL」：官方直连会把订单 TTL 直接写成上游的
		// time_expire / qr_code_timeout_express，用相对时间会让上游有效期与本地
		// expire_at 分叉（本地已过期、二维码还能付）。
		ExpireAt: expireAt,
	})
	if createErr != nil {
		s.markPayError(jobCtx, o.ID, createErr)
		logger.L().Warn("创建支付失败",
			zap.Uint64("order_id", o.ID), zap.String("channel", ch.ID),
			zap.Int64("amount_cent", in.amountCent), zap.Error(createErr))
		return nil, mapGatewayErr(createErr)
	}

	// 幂等回写：`pay_url = '' AND qr_ref = ''` 保证并发重试只有一次写入生效。
	// 必须同时判两列：官方直连的支付信息只在 qr_ref 里（pay_url 恒为空），
	// 只判 pay_url 等于没有守卫。
	if err := s.db.WithContext(jobCtx).Model(&model.Order{}).
		Where("id = ? AND pay_url = '' AND qr_ref = ''", o.ID).
		Updates(map[string]any{
			"pay_url":          res.PayURL,
			"qr_ref":           res.QRRef,
			"channel_order_id": res.ChannelOrderID,
			"pay_attempts":     gorm.Expr("pay_attempts + 1"),
			"pay_error":        "",
		}).Error; err != nil {
		// 回写失败不回滚订单：订单仍在 pending，用户可通过「重试」或查单恢复。
		logger.L().Error("回写支付信息失败",
			zap.Uint64("order_id", o.ID), zap.Error(err))
	}
	o.PayURL, o.QRRef, o.ChannelOrderID = res.PayURL, res.QRRef, res.ChannelOrderID
	logger.L().Info("创建支付成功",
		zap.Uint64("order_id", o.ID), zap.String("channel", ch.ID),
		zap.String("protocol", ch.Protocol), zap.Int64("amount_cent", in.amountCent))

	return resultOf(&o), nil
}

// markPayError 记录创建支付失败原因（截断后落库，避免超长 errmsg 触发 22001 回滚整个事务）。
func (s *Service) markPayError(ctx context.Context, orderID uint64, cause error) {
	msg := textx.TruncateRunes(cause.Error(), 180)
	if err := s.db.WithContext(ctx).Model(&model.Order{}).Where("id = ?", orderID).
		Updates(map[string]any{
			"pay_error":    msg,
			"pay_attempts": gorm.Expr("pay_attempts + 1"),
		}).Error; err != nil {
		logger.L().Warn("记录支付失败原因失败", zap.Uint64("order_id", orderID), zap.Error(err))
	}
}

// mapGatewayErr 把协议层错误翻译成对客错误码。
//
// 分类不是为了好看：参数/签名错误要告警给管理员（配置问题），
// 订单已存在要转查单（不是失败），一律 502 会让配置错误无声无息。
func mapGatewayErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, payment.ErrOrderExists):
		return errs.PayOrderExists
	case errors.Is(err, payment.ErrGatewayBusy):
		return errs.PayGatewayBusy
	case errors.Is(err, payment.ErrNotConfigured):
		return errs.PayNotConfigured
	case errors.Is(err, payment.ErrUnsupportedMethod):
		// 渠道还在但方式不匹配（EPay 配了 aggregate、或渠道方式被改后旧页面重试）。
		// 这不是网关故障，别让用户以为「系统坏了」。
		return errs.PayMethodUnavailable
	case errors.Is(err, payment.ErrInvalidAmount):
		return errs.InvalidParam
	case errors.Is(err, payment.ErrNoPayURL):
		return errs.PayGatewayError
	case errors.Is(err, payment.ErrSignInvalid):
		// 上游响应验签失败：对外仍是「支付网关错误」（不向用户泄露验签细节），
		// 但必须与「网关故障」分开 —— 前者意味着响应可能被篡改或公钥配错，
		// 后者是上游抖动，两者的排查方向完全不同。原始错误由调用方的 zap.Error 记录。
		return errs.PayGatewayError
	default:
		return errs.PayGatewayError
	}
}
