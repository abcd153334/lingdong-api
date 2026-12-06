package systemconfig

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/netguard"
	"lingdong-api/internal/service/payment"
)

// payChannelIDPattern 是支付渠道稳定 ID 的格式：与订单 pay_channel_id 列宽（32）一致，
// 且必须是 URL 安全字符 —— 它会出现在回调路径 /api/pay/{id}/notify 里。
var payChannelIDPattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// validatePayChannels 校验支付渠道配置。
//
// 三条原则：
//  1. **必填只校验「本次改动过」的启用渠道**。种子里 epay 的 key 就是空串且 enabled=true，
//     若对所有启用渠道强制必填，管理员点任何一次保存都会 400 —— 而那个空值正是种子自己写的。
//  2. 网关地址必须 https。http 会被上游 301 到 https，而支付出站客户端禁止重定向，
//     表现为「地址不被允许」，完全看不出真实原因。
//  3. 删除渠道前检查在途订单。删掉后 FindChannel 返回 false，在途订单的回调永远无法验签，
//     钱收了额度不到账，且网关重试 6 次后放弃，连补单线索都没有。
func validatePayChannels(ctx context.Context, gdb *gorm.DB, next, prev map[string]json.RawMessage) error {
	var list []payment.Channel
	if err := json.Unmarshal(next["pay_channels"], &list); err != nil {
		return badConfig("支付渠道格式不合法")
	}
	// JSON 的 null 解出来是 nil（不是错误）。不归一化就会把 null 原样落库，
	// 之后 payment.Channels() 与前端 .map 都会拿到 nil，且前端会以为「配置丢了」。
	if list == nil {
		list = []payment.Channel{}
	}

	prevByID := map[string]payment.Channel{}
	if raw, ok := prev["pay_channels"]; ok {
		var old []payment.Channel
		if json.Unmarshal(raw, &old) == nil {
			for _, ch := range old {
				prevByID[ch.ID] = ch
			}
		}
	}

	seen := map[string]bool{}
	seenName := map[string]bool{}
	nextIDs := map[string]bool{}
	// 同协议内商户标识必须唯一：两条渠道用同一套 app_id/pid 时，回调的商户号
	// 一致性校验（merchantOf）会把正常订单判成「不一致」转人工；
	// 更糟的是运营分不清钱到底进了哪个通道，所以要在保存期就拦住。
	seenMerchant := map[string]string{}
	for i := range list {
		ch := &list[i]
		ch.ID = strings.TrimSpace(ch.ID)
		ch.Name = strings.TrimSpace(ch.Name)
		if ch.ID == "" || ch.Name == "" {
			return badConfig("支付渠道 id/名称不能为空")
		}
		if !payChannelIDPattern.MatchString(ch.ID) {
			return badConfig(fmt.Sprintf("支付渠道 id「%s」不合法：只能用小写字母/数字/下划线/中划线，长度 1–32", ch.ID))
		}
		if strings.Contains(ch.Name, "-") {
			// 订单的 pay_channel 快照是「渠道名-支付方式」，历史回填按第一个 '-' 拆；
			// 名字里再带 '-' 会让拆分错位（看不出错，但迁移会映射到错误的渠道）。
			return badConfig(fmt.Sprintf("支付渠道名称「%s」不能包含中划线（-）", ch.Name))
		}
		if seen[ch.ID] {
			return badConfig("支付渠道 id 重复")
		}
		seen[ch.ID] = true
		nextIDs[ch.ID] = true
		// 名称不强制唯一（现网历史配置里可能已有同名，硬校验会让存量库连改名都保存不了），
		// 但订单的 pay_channel 快照是「渠道名-支付方式」，重名会让对账分不清是哪条渠道。
		if seenName[ch.Name] {
			logger.L().Warn("支付渠道名称重复：订单快照按名称展示，重名会让对账难以区分",
				zap.String("channel", ch.ID), zap.String("name", ch.Name))
		}
		seenName[ch.Name] = true

		proto := payment.ParseProtocol(ch.Protocol)
		oldCh, existed := prevByID[ch.ID]
		if strings.TrimSpace(ch.Protocol) != "" && !proto.Valid() {
			// **回滚保护**：这条检查对所有渠道生效且在最前面，若一律 400，
			// 那么新协议上线后一旦回滚（新版本里 Valid() 不含它），库里存在该协议的
			// 渠道就会让**整页配置无法保存**（连改站点名都 400）。
			// 规则与 aggregate 一致：只拒「本次新引入」的未知协议，存量原样放行。
			if existed && oldCh.Protocol == ch.Protocol {
				logger.L().Warn("支付渠道的协议在当前版本未实现，保留原样（禁止新引入）",
					zap.String("channel", ch.ID), zap.String("protocol", ch.Protocol))
			} else {
				return badConfig(fmt.Sprintf("支付渠道「%s」的协议不支持：%s（只支持 %s）",
					ch.Name, ch.Protocol, strings.Join(payment.ProtocolNames(), " / ")))
			}
		}
		// 协议不可变：回调验签、查单、退款、订单快照全部按 ch.Protocol 分发，
		// 已支付订单的原路退款也走它 —— 改协议会让这些订单退化成「只能回退余额」。
		// 唯一放行的是 "" → 有效值（历史渠道 / 占位补全），那不是「换协议」。
		if oldCh, existed := prevByID[ch.ID]; existed {
			if oldProto := payment.ParseProtocol(oldCh.Protocol); oldProto.Valid() && proto != oldProto {
				return badConfig(fmt.Sprintf("支付渠道「%s」的协议创建后不可修改（%s → %s）：如需更换请新增一条并停用旧的",
					ch.Name, oldCh.Protocol, ch.Protocol))
			}
		}

		// 支付方式归一化：接受中文别名（老前端/旧配置），但**只允许枚举落库**。
		ms, dropped := payment.NormalizeMethods(ch.Methods)
		if len(dropped) > 0 {
			return badConfig(fmt.Sprintf("支付渠道「%s」的支付方式「%s」无法识别（只支持微信支付 / 支付宝）",
				ch.Name, strings.Join(dropped, "、")))
		}
		ch.Methods = payment.MethodStrings(ms)
		// 聚合支付只作兜底产物（Options 在拿不到任何具体方式时才生成），不允许运营新选：
		// 选了它收银台就会出现「微信支付」和「聚合支付」两个按钮，用户点聚合后还能改选。
		// 但存量渠道（M7 之前的单 APPID 虎皮椒）库里就是 aggregate —— 若一律拒绝，
		// 运营改一个无关参数就会锁死整个配置页保存，所以只拒「本次新引入」。
		if containsMethod(ms, payment.MethodAggregate) {
			hadAggregate := false
			if oldCh, existed := prevByID[ch.ID]; existed {
				oldMS, _ := payment.NormalizeMethods(oldCh.Methods)
				hadAggregate = containsMethod(oldMS, payment.MethodAggregate)
			}
			if !hadAggregate {
				return badConfig(fmt.Sprintf("支付渠道「%s」不能选择「聚合支付」：请按微信 / 支付宝分别新增渠道（聚合仅用于兼容历史配置）", ch.Name))
			}
		}
		if proto == payment.ProtocolXunhuPay && len(ms) > 1 {
			// 虎皮椒的微信/支付宝是两套独立 APPID，一条渠道只有一个；
			// 勾两个必然出现「选支付宝却进微信通道」。
			return badConfig(fmt.Sprintf("虎皮椒渠道「%s」只能选择一种支付方式（微信或支付宝）：请分别为两者各建一条渠道", ch.Name))
		}
		// 方式白名单：method_mode 只表达「选几个」，表达不了「能选哪些」——
		// 微信 Native 只能收微信、支付宝当面付只能收支付宝，配错必然下单失败。
		// 只校验「具体方式」：aggregate 由上面的存量兼容分支处理，不在白名单里。
		if sch, ok := payment.SchemaOf(proto); ok {
			if sch.MethodMode == payment.MethodModeSingle && len(ms) > 1 && proto != payment.ProtocolXunhuPay {
				return badConfig(fmt.Sprintf("支付渠道「%s」（%s）只能选择一种支付方式", ch.Name, sch.Label))
			}
			for _, m := range ms {
				if !m.Specific() {
					continue
				}
				if !schemaAllowsMethod(sch, m) {
					return badConfig(fmt.Sprintf("支付渠道「%s」（%s）不支持「%s」（只支持 %s）",
						ch.Name, sch.Label, m.Label(), schemaMethodLabels(sch)))
				}
			}
		}
		if ch.Enabled && len(ms) == 0 {
			// 启用却不选方式，收银台会出现一张只有渠道名的卡，用户不知道点进去是什么。
			return badConfig(fmt.Sprintf("启用中的渠道「%s」必须至少选择一种支付方式", ch.Name))
		}

		if merchant := paymentMerchantID(*ch); merchant != "" {
			key := ch.Protocol + "\x00" + merchant
			if prevID, ok := seenMerchant[key]; ok {
				return badConfig(fmt.Sprintf("渠道「%s」与「%s」使用了相同的商户标识（%s），请确认是否重复配置",
					ch.Name, prevID, merchant))
			}
			seenMerchant[key] = ch.Name
		}

		// 只校验**仍在管理台暴露**的端点。
		//
		// query_address / refund_address 已从 schema 移除（改由 pay_address 推导），
		// 运营在界面上改不了它们。若继续对它们强制 https：存量里一个 http 值就会让
		// 「连改站点名都 400」，而用户没有任何自救手段 —— 与 M7 的 aggregate 事故同型。
		// 存量非 https 值改为 Warn：不阻断保存，但日志可追溯（运维文档说明补救办法）。
		{
			addr := strings.TrimSpace(ch.Params.PayAddress)
			if addr != "" {
				if !strings.HasPrefix(strings.ToLower(addr), "https://") {
					return badConfig(fmt.Sprintf("支付渠道「%s」的网关地址必须使用 https", ch.Name))
				}
				if err := netguard.ValidateURL(addr, netguard.Policy{}); err != nil {
					return badConfig(fmt.Sprintf("支付渠道「%s」的网关地址不合法", ch.Name))
				}
			}
		}
		for _, legacy := range []struct{ field, val string }{
			{"query_address", ch.Params.QueryAddress},
			{"refund_address", ch.Params.RefundAddress},
		} {
			v := strings.TrimSpace(legacy.val)
			if v == "" || strings.HasPrefix(strings.ToLower(v), "https://") {
				continue
			}
			logger.L().Warn("渠道的入站地址仍为非 https（已从管理台移除，不再阻断保存）",
				zap.String("channel", ch.Name), zap.String("field", legacy.field), zap.String("value", v))
		}

		// 格式自洽性（PEM 可解析 / APIv3 密钥长度 / 序列号格式 / 公钥 ID 前缀）：
		// **非空即校验，与 enabled 无关**。运营把掩码改坏、把私钥粘到公钥框，
		// 保存时立刻报错，而不是等到「启用后第一笔支付失败」才发现。
		//
		// 未改动且停用的渠道放行：否则一条历史脏数据会让整页配置无法保存
		// （与 sameChannel 豁免同一套思路：新增校验只对本次变更生效）。
		unchanged := existed && sameChannel(oldCh, *ch)
		if ch.Enabled || !unchanged {
			if err := payment.ValidateChannelShape(*ch); err != nil {
				return badConfig(err.Error())
			}
		}

		if !ch.Enabled {
			continue
		}
		if unchanged {
			// 未改动的启用渠道放行：否则一条历史脏数据（种子里就有空值）会让整页配置
			// 无法保存，运营连修的机会都没有。
			//
			// 但「启用 + 必填不全」是收款链路的事故：这类渠道已被 ChannelUsable 挡在
			// 收银台之外，回调也会因为无法验签被 fail-closed 拒绝。所以保存时必须留下
			// ERROR 痕迹，让运维在日志/对账里能立刻发现，而不是以为「页面能保存 = 配置没问题」。
			if err := payment.ValidateChannelRequired(*ch); err != nil {
				logger.L().Error("已启用渠道的必填项不全：已从收银台隐藏，回调将被拒绝",
					zap.String("channel", ch.Name), zap.String("id", ch.ID), zap.Error(err))
			}
			continue
		}
		// 协议为空 = 未实现的占位（历史 wxpay / alipay）。允许保留但**不允许启用**：
		// Options() 对空协议直接 continue，启用只会让运营以为「已经能收款了」。
		// 放在 sameChannel 豁免之后：历史上本就「启用 + 空协议」的渠道改别的字段
		// 仍可保存（否则整个配置页会被一条脏数据锁死），但新开启/新启用会被拦。
		if !proto.Valid() {
			return badConfig(fmt.Sprintf("支付渠道「%s」未选择协议，不能启用（请先选择 %s）",
				ch.Name, strings.Join(payment.ProtocolNames(), " / ")))
		}
		// 必填项由 schema 的 Required 声明驱动（不再按协议写 switch）：
		// 新增协议时只改 schema，漏写必填不会被静默放过。
		if err := payment.ValidateChannelRequired(*ch); err != nil {
			return badConfig(err.Error())
		}
	}

	// reserved 键（query_address / refund_address / return_url / callback_url）
	// 已从管理台移除，运营看不到也改不了。若本次提交把它们变成空串，只可能是
	// 客户端裁剪了未显示的字段 —— 用旧值补回。ChannelParams 无 omitempty，
	// 不补就会被全量 marshal 写回成空串，且没有任何界面能让它回来。
	for i := range list {
		if oldCh, ok := prevByID[list[i].ID]; ok {
			payment.RestoreReservedParams(&list[i], oldCh)
		}
	}

	// 归一化结果必须写回 next：③ 落库与 ④ 热更新都读 next，
	// 不回写就会出现「校验用 code、库里还是中文」的错位。
	if normalized, err := json.Marshal(list); err == nil {
		next["pay_channels"] = normalized
	}

	if gdb == nil {
		return nil
	}
	for id, oldCh := range prevByID {
		if nextIDs[id] {
			continue
		}
		var n int64
		// 四类都要拦，理由都是「账还没闭上」：
		//   refunding —— 退款巡检靠 FindChannel(pay_channel_id) 查上游退款状态，
		//                渠道删了这笔退款永远查不到终态：钱已退、额度已扣，账再也平不了。
		//   expired   —— 用户可能在关单前就付了钱，回调迟到；补认领要按渠道回查上游，
		//                渠道没了就永远认不了这笔钱。
		//   pending / need_manual —— 在途原单，删除后无法查单也无法原路退款。
		if err := gdb.WithContext(ctx).Model(&model.Order{}).
			Where("pay_channel_id = ? AND status IN ?", id,
				[]string{model.OrderPending, model.OrderNeedManual, model.OrderRefunding, model.OrderExpired}).
			Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return badConfig(fmt.Sprintf("渠道「%s」仍有 %d 笔在途/退款中/已过期订单，不能删除（可改为停用）", oldCh.Name, n))
		}
		// 已支付订单允许删除（历史快照仍在订单上），但要让运营知道后果：
		// 删掉渠道后这些订单无法再走原路退款，只能「仅回退平台余额」。
		var paid int64
		if err := gdb.WithContext(ctx).Model(&model.Order{}).
			Where("pay_channel_id = ? AND status = ?", id, "paid").Count(&paid).Error; err == nil && paid > 0 {
			logger.L().Warn("删除支付渠道：该渠道仍有已支付订单，删除后只能手工退款",
				zap.String("channel", id), zap.Int64("paid_orders", paid))
		}
	}
	return nil
}

// containsMethod 判断归一化后的方式列表是否含目标项。
func containsMethod(ms []payment.Method, target payment.Method) bool {
	for _, m := range ms {
		if m == target {
			return true
		}
	}
	return false
}

// paymentMerchantID 返回渠道的商户标识（用于保存期查重）。
//
// 四套协议各自对应一个「上游认的身份」：易支付 pid / 虎皮椒 app_id /
// 微信商户号 / 支付宝应用 app_id。同一协议内两条渠道用同一个身份时，
// 回调的商户号一致性校验会把正常订单判成「不一致」转人工。
func paymentMerchantID(ch payment.Channel) string {
	switch payment.ParseProtocol(ch.Protocol) {
	case payment.ProtocolEpay:
		return strings.TrimSpace(ch.Params.PID)
	case payment.ProtocolXunhuPay:
		return strings.TrimSpace(ch.Params.AppID)
	case payment.ProtocolWxpay:
		return strings.TrimSpace(ch.Params.MchID)
	case payment.ProtocolAlipay:
		return strings.TrimSpace(ch.Params.AppID)
	}
	return ""
}

// schemaAllowsMethod 判断协议 schema 是否允许该支付方式。
func schemaAllowsMethod(sch payment.ChannelSchema, m payment.Method) bool {
	for _, allowed := range sch.Methods {
		if allowed == string(m) {
			return true
		}
	}
	return false
}

// schemaMethodLabels 把 schema 允许的方式翻成中文，用于错误文案。
func schemaMethodLabels(sch payment.ChannelSchema) string {
	labels := make([]string, 0, len(sch.Methods))
	for _, allowed := range sch.Methods {
		labels = append(labels, payment.MethodLabel(allowed))
	}
	if len(labels) == 0 {
		return "微信支付 / 支付宝"
	}
	return strings.Join(labels, " / ")
}

// sameChannel 判断两次提交的渠道是否等价（决定「只校验改动过的渠道」是否放行）。
//
// 必须包含 Enabled 与 Methods：只改支付方式（或把方式清空）也要触发必填校验，
// 否则「启用渠道一个方式都不选」这条规则可以从后门绕过去。
//
// Methods 比较的是**归一化后**的序列：库里的 wechat 与前端提交的「微信支付」
// 是同一个东西，不归一化会把「什么都没改」误判成改动，导致管理员每次保存
// 都被要求补齐种子里的空参数。
func sameChannel(a, b payment.Channel) bool {
	if a.Enabled != b.Enabled {
		return false
	}
	am, _ := payment.NormalizeMethods(a.Methods)
	bm, _ := payment.NormalizeMethods(b.Methods)
	if len(am) != len(bm) {
		return false
	}
	for i := range am {
		if am[i] != bm[i] {
			return false
		}
	}
	ja, errA := json.Marshal(a.Params)
	jb, errB := json.Marshal(b.Params)
	if errA != nil || errB != nil {
		return false
	}
	return string(ja) == string(jb)
}
