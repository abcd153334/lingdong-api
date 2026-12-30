package modelcfg

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/relay/adapters"
	specdsl "lingdong-api/internal/relay/spec"
	"lingdong-api/internal/service/contract"
	specsvc "lingdong-api/internal/service/spec"
)

// maxWeight 是权重/优先级的上限（与人工保存一致）。
//
// 不设上限时，AI 可以写 10^9 —— 同层其它渠道会被永远饿死，
// 而现象只是"某些渠道没流量了"，几乎无法归因。
const maxWeight = 1000

// BindingNote 是一条**非阻断**告警：绑定已经保存成功，但首次调用可能失败。
//
// 为什么不做成硬错误：绑定与渠道配置是两个页面，合理的操作顺序可能相反
// （先绑模型、后补渠道 model_overrides）。强行拦截会把「顺序问题」变成「配置死锁」。
// 但也不能静默：没有这条告警，运营只能等用户报障才知道模型用不了。
type BindingNote struct {
	// ChannelID 指向出问题的渠道（前端据此定位到抽屉里的那一行）。
	ChannelID uint64 `json:"channel_id"`
	// UpstreamModel 是这次提交的上游模型名（便于对照）。
	UpstreamModel string `json:"upstream_model"`
	// Message 是给运营看的可读原因，可能包含可直接粘贴的配置片段。
	Message string `json:"message"`
}

// channelRow 是校验期需要的渠道快照（一次查出，避免逐条回表）。
type channelRow struct {
	ID             uint64
	Name           string
	AdapterID      string
	Status         int
	AdapterOptions model.JSON
}

// NormalizeBindings 校验并归一绑定集合（**新建模型**路径：库里还没有该模型的状态）。
//
// 七条规则都是"写进去不报错、运行期才炸"的那一类：
// 渠道不存在/停用/模态不匹配 → 模型在目录里可见但每次调用 503；
// 同一渠道两条 → 撞唯一索引，报错里没有任何业务信息；
// 一条启用都没有 → 模型既不进目录也不报错，运营以为上线了。
func NormalizeBindings(tx *gorm.DB, modality string, items []Binding) ([]Binding, error) {
	out, _, err := normalizeBindings(tx, modality, nil, items)
	return out, err
}

// NormalizeBindingsWithNotes 与 NormalizeBindings 相同，但把“绑定已保存但可能跑不通”
// 的非阻断告警一并返回给调用方（创建模型时并入 warnings）。
func NormalizeBindingsWithNotes(tx *gorm.DB, modality string, items []Binding) ([]Binding, []BindingNote, error) {
	return normalizeBindings(tx, modality, nil, items)
}

// NormalizeReplace 是**替换已有模型绑定**的唯一校验入口（人工抽屉、AI apply 都走它）。
//
// 与 NormalizeBindings 的差别只有三处，都是「已有库内状态」才能判的：
//  1. 存量豁免：库里已存在的渠道不再重判「是否启用 / 适配器是否支持模态」——
//     渠道被自动封禁后，运营在模型页改个显示名都要保存，逐条重判会把配置页锁死；
//  2. 前后对比：只拦「本来能路由、这次被改成不能路由」的动作（P0-13 的静默不一致）；
//  3. 预检：对启用绑定跑一次适配器预检，产出非阻断告警（见 relay.ModelPreflighter）。
func NormalizeReplace(tx *gorm.DB, m *model.Model, items []Binding) ([]Binding, []BindingNote, error) {
	if m == nil {
		return nil, nil, fe("bindings", "模型不存在")
	}
	return normalizeBindings(tx, m.Modality, m, items)
}

// normalizeBindings 是两条入口的共享实现。m 为 nil 表示新建（没有库内状态）。
func normalizeBindings(tx *gorm.DB, modality string, m *model.Model, items []Binding) ([]Binding, []BindingNote, error) {
	// 重复渠道的处理按路径分：
	//   - 新建（m == nil，AI 提案 / 建模型带绑定）：报错。重复说明 plan 写错了，
	//     静默去重会让模型永远学不会；
	//   - 替换（m != nil，人工整页 PUT）：后出现的覆盖先出现的。整页回传的语义是
	//     「最后一次编辑生效」，硬拒会让前端某些回传顺序直接 400。
	seen := make(map[uint64]int, len(items))
	out := make([]Binding, 0, len(items))
	for i := range items {
		b := items[i]
		// 空 = 与模型 ID 同名（唯一回落点是 relay/router.go 的 selectCandidates）。
		//
		// 这里**不再拒绝空**：同名是绝大多数情况（出厂预设里 24 个模型有 19 个同名），
		// 强制每个渠道都填一遍既啰嗦又必然被前端用"留空补成 ID"绕开 —— 那会让库里
		// 再也分不清"运营显式写了这个名字"与"没配"。空值本身是信息，保留它。
		b.UpstreamModel = strings.TrimSpace(b.UpstreamModel)
		if b.ChannelID == 0 {
			return nil, nil, fe(fmt.Sprintf("bindings[%d].channel_id", i), "必须指定渠道")
		}
		if b.Weight <= 0 {
			b.Weight = 1
		}
		if b.Priority <= 0 {
			b.Priority = 1
		}
		if b.Weight > maxWeight || b.Priority > maxWeight {
			return nil, nil, fe(fmt.Sprintf("bindings[%d]", i), "权重与优先级必须在 1..%d 之间", maxWeight)
		}
		if prev, dup := seen[b.ChannelID]; dup {
			if m == nil {
				return nil, nil, fe(fmt.Sprintf("bindings[%d].channel_id", i),
					"与第 %d 项指向同一个渠道（同一模型在同一渠道上只能有一条绑定）", prev+1)
			}
			out[prev] = b
			continue
		}
		seen[b.ChannelID] = len(out)
		out = append(out, b)
	}

	// ② 清空绑定：在售模型不能清（清了就是"启用 + 零可用绑定"，目录里消失、列表里仍显示已启用）。
	if len(out) == 0 {
		if m == nil {
			return nil, nil, ErrNoEnabledBinding
		}
		if m.Enabled {
			before, err := CountUsableBindings(tx, m.ID)
			if err != nil {
				return nil, nil, err
			}
			if before > 0 {
				return nil, nil, fe("bindings", "该模型目前在售：至少保留一条「启用绑定 + 启用渠道」，或先停用该模型再调整。"+
					"要换渠道请先启用新渠道的绑定、再停用旧渠道的（反过来会先变成零可用而被拒）")
			}
		}
		return out, []BindingNote{}, nil
	}

	// ③ 一次查出全部渠道（含 adapter_options，供预检解析；该列不含密钥）。
	ids := make([]uint64, 0, len(out))
	for _, b := range out {
		ids = append(ids, b.ChannelID)
	}
	var chans []channelRow
	if err := tx.Model(&model.Channel{}).
		Select("id", "name", "adapter_id", "status", "adapter_options").
		Where("id IN ?", ids).Scan(&chans).Error; err != nil {
		return nil, nil, err
	}
	byID := make(map[uint64]channelRow, len(chans))
	for _, ch := range chans {
		byID[ch.ID] = ch
	}

	// ④ 存量集合（新建模型时为空，于是全部走严格判定）。
	existing := make(map[uint64]bool, len(out))
	if m != nil {
		var old []uint64
		if err := tx.Model(&model.ModelBinding{}).Where("model_id = ?", m.ID).
			Pluck("channel_id", &old).Error; err != nil {
			return nil, nil, err
		}
		for _, id := range old {
			existing[id] = true
		}
	}

	notes := make([]BindingNote, 0, 2)
	hasEnabled := false
	for i := range out {
		b := out[i]
		ch, ok := byID[b.ChannelID]
		if !ok {
			return nil, nil, fe(fmt.Sprintf("bindings[%d].channel_id", i), "渠道 #%d 不存在或已删除", b.ChannelID)
		}
		if !existing[b.ChannelID] {
			if ch.Status != model.ChannelStatusEnabled {
				return nil, nil, fe(fmt.Sprintf("bindings[%d].channel_id", i),
					"渠道「%s」已停用，不能作为绑定目标", ch.Name)
			}
		}
		// 绑定级适配器：显式值必须可解析；空值按“原生优先、OpenAI 兜底”解析。
		// 不支持该模态只记告警，不阻断保存（管理员确认上游实际能力）。
		adapterID, warn, rerr := ResolveBindingAdapter(tx, ch.AdapterID, b.AdapterID, modality)
		if rerr != nil {
			return nil, nil, rerr
		}
		b.AdapterID = adapterID
		// AutoDL 绑定里显式填写的上游模型名就是单工作流 ID（哨兵 autodl-video 除外）。
		// 非法字符集不落库：否则运行期拼 URL 才报配置错，运营在保存时看不到原因。
		if adapterID == "autodl" && b.UpstreamModel != "" &&
			!adapters.AutoDLUpstreamModelIsLegacy(b.UpstreamModel) &&
			!adapters.ValidAutoDLWorkflowID(b.UpstreamModel) {
			return nil, nil, fe(fmt.Sprintf("bindings[%d].upstream_model", i),
				"AutoDL 工作流 ID 只能是 1-64 位字母/数字/下划线/连字符")
		}
		out[i] = b
		if warn != "" {
			notes = append(notes, BindingNote{
				ChannelID: b.ChannelID, UpstreamModel: b.UpstreamModel, Message: warn,
			})
		}
		// 存量绑定：渠道状态与模态都不重判（见函数注释的豁免说明）。
		if b.Enabled {
			hasEnabled = true
		}
		// 预检只对「会真正路由」的绑定做：禁用绑定或停用渠道不产生告警噪音。
		if m != nil && b.Enabled && ch.Status == model.ChannelStatusEnabled {
			if pf, supported := relay.PreflightModel(b.AdapterID, m.ID, []byte(ch.AdapterOptions)); supported {
				switch {
				case !pf.OK:
					notes = append(notes, BindingNote{
						ChannelID: b.ChannelID, UpstreamModel: b.UpstreamModel,
						Message: "该渠道可能无法承接模型 " + m.ID + "：" + pf.Reason,
					})
				case pf.Note != "":
					notes = append(notes, BindingNote{
						ChannelID: b.ChannelID, UpstreamModel: b.UpstreamModel,
						Message: pf.Note,
					})
				}
			}
		}
	}

	// ⑤ 新建模型必须有至少一条启用绑定（否则建出来就是不可用）。
	if m == nil && !hasEnabled {
		return nil, nil, ErrNoEnabledBinding
	}

	// ⑥ 在售模型的「可路由」不能被这次保存改写成「不可路由」。
	if m != nil && m.Enabled && !hasEnabled {
		before, err := CountUsableBindings(tx, m.ID)
		if err != nil {
			return nil, nil, err
		}
		if before > 0 {
			return nil, nil, fe("bindings", "该模型目前在售：至少保留一条「启用绑定 + 启用渠道」，或先停用该模型再调整。"+
				"要换渠道请先启用新渠道的绑定、再停用旧渠道的（反过来会先变成零可用而被拒）")
		}
	}

	// ⑦ 端点覆盖：契约声明的每个端点都要有启用绑定能承接。
	if m != nil {
		if err := checkCoverageOf(tx, byID, out, contractEndpoints(tx, m.ID), m.Modality); err != nil {
			return nil, nil, err
		}
	}
	// ⑧ 图片 async：manifest 声明了 async，就必须有真正支持异步出图的启用绑定。
	if m != nil {
		if err := checkImageAsyncBinding(tx, m, byID, out); err != nil {
			return nil, nil, err
		}
	}
	return out, notes, nil
}

// contractEndpoints 从 model_contracts 取模型的端点键（无契约行 = 无端点）。
func contractEndpoints(tx *gorm.DB, modelID string) []string {
	facts, err := contract.FactsOf(tx, modelID)
	if err != nil {
		return nil
	}
	return contract.OperationEndpointsFromStrings(facts.Operations)
}

// CheckCoverage 校验"契约声明的端点"能否被至少一个启用绑定承接。
//
// 这是唯一实现：提案期的覆盖校验也走这里（试跑），不再另写一份规则。
func CheckCoverage(tx *gorm.DB, items []Binding, endpoints []string, modality string) error {
	ids := make([]uint64, 0, len(items))
	for _, b := range items {
		if b.Enabled {
			ids = append(ids, b.ChannelID)
		}
	}
	var chans []channelRow
	if len(ids) > 0 {
		if err := tx.Model(&model.Channel{}).
			Select("id", "name", "adapter_id", "status").
			Where("id IN ?", ids).Scan(&chans).Error; err != nil {
			return err
		}
	}
	byID := make(map[uint64]channelRow, len(chans))
	for _, ch := range chans {
		byID[ch.ID] = ch
	}
	return checkCoverageOf(tx, byID, items, endpoints, modality)
}

// checkCoverageOf 用已查出的渠道快照做端点覆盖判定（避免逐条回表）。
//
// 未知端点写法一律**跳过**（不报错）：新增键已在 validateEndpointKeys 拦掉
// （CreateTx/UpdateTx 都走它），能走到这里的未知键只可能是**历史脏值**
// （老库里的别名/运营备注），硬拒会让"只改个权重"都保存不了。真正不支持的
// 端点会在运行期被模态/端点闸门拦住。
func checkCoverageOf(tx *gorm.DB, byID map[uint64]channelRow, items []Binding, endpoints []string, modality string) error {
	// 没声明端点 = 没有额外承诺，没什么可校验的。
	//
	// `models.endpoints` 是**增量声明**（在模态默认之外还支持哪些端点），不是白名单：
	// 运行期 relay/modality.go 的 modalityAllows 先看显式声明、再按「模态相等」兜底；
	// 提案层的 schema 也写着「留空则按模态派生」。三处口径必须一致。
	//
	// 这里曾经把「空」判成硬错误（文案：必须声明该模型支持的端点）。它挡住了两件
	// 本来能成的事，且都无解：
	//   1. 管理台的模型表单没有端点项 —— 运营建的模型端点恒为空，
	//      于是**任何一次绑定保存都 400**，而报错指向一个界面上改不了的字段；
	//   2. 老库里的出厂模型（duomi 组按 2026-11-11 的定义写入）端点列还是 NULL，
	//      同理再也存不了绑定。
	// 「出厂模型必须声明端点」由 presets 管：出厂定义校验 + 版本升版时收敛结构字段。
	if len(endpoints) == 0 {
		return nil
	}
	adapters := make([]string, 0, len(items))
	anyModality := modality == ""
	for _, b := range items {
		if !b.Enabled {
			continue
		}
		ch, ok := byID[b.ChannelID]
		if !ok {
			continue
		}
		// D3：覆盖判定的"承接"必须与"可路由"同口径 —— 停用渠道不参与承接。
		// 之前只看 b.Enabled，不看 ch.Status，会造出「渠道 B 已停用但承接 images/edits」
		// 的假覆盖：文档把模型列进"图像编辑"，用户调 edits 却全候选失败。
		if ch.Status != model.ChannelStatusEnabled {
			continue
		}
		adapterID := model.EffectiveAdapterID(b.AdapterID, ch.AdapterID)
		if !anyModality && adapterSatisfiesModality(tx, adapterID, modality) {
			anyModality = true
		}
		adapters = append(adapters, adapterID)
	}
	// 连一个能承接该模态的适配器都没有：覆盖校验只会把“管理员已确认上游能力”
	// 的组合再次拦死。此时只保留绑定面板的黄色告警，不再报端点覆盖错误。
	if !anyModality {
		return nil
	}
	// 一条启用绑定都没有 → 端点覆盖无从谈起（那是「模型整体不可路由」，
	// 由「在售模型不能改成零可用」那条规则负责），这里不能重复报同一个问题：
	// 非在售模型允许全停用，报「端点没承接」只会让人以为要改 endpoints。
	if len(adapters) == 0 {
		return nil
	}
	for _, key := range endpoints {
		if _, ok := apidoc.KindOfEndpointKey(key); !ok {
			// 未知端点：新增键已被 validateEndpointKeys 拦，这里只可能是历史脏值，跳过。
			continue
		}
		covered := false
		for _, id := range adapters {
			if adapterCovers(tx, id, key) {
				covered = true
				break
			}
		}
		if !covered {
			return fe("endpoints", "声明的端点 %q 没有任何启用绑定能承接（会出现在文档里但调用必然失败）", key)
		}
	}
	return nil
}

// adapterSatisfiesModality 判断渠道适配器能否服务该模态。
//
// 规格适配器必须用**事务内**的规格定义判（注册表里还没有它）：
// 否则"新建规格 → 新建渠道 → 新建模型 → 建绑定"这条最常见的提案
// 会在最后一步被判成"适配器不支持该模态"。
func adapterSatisfiesModality(tx *gorm.DB, adapterID, modality string) bool {
	slug, isSpec := specsvc.SlugOf(adapterID)
	if !isSpec {
		return relay.AdapterSatisfiesModality(adapterID, modality)
	}
	var row model.AdapterSpec
	if err := tx.Where("slug = ?", slug).Limit(1).Find(&row).Error; err != nil || row.ID == 0 {
		return false
	}
	sp, err := specdsl.Decode(row.Spec)
	if err != nil {
		return false
	}
	return relay.AdapterSatisfiesModalityCaps(sp.Caps(), modality, sp.SupportsEndpointKey)
}

// adapterCovers 判断某适配器能否承接端点。
//
// 规格适配器必须查**传入的连接**：同一提案里"建规格 + 建渠道 + 建模型"时，
// 规格尚未提交，relay 的注册表里没有它，用 relay.SupportsEndpointOn 会误判。
func adapterCovers(tx *gorm.DB, adapterID, key string) bool {
	if slug, ok := specsvc.SlugOf(adapterID); ok {
		var row model.AdapterSpec
		if err := tx.Where("slug = ?", slug).Limit(1).Find(&row).Error; err != nil || row.ID == 0 {
			return false
		}
		sp, err := specdsl.Decode(row.Spec)
		if err != nil {
			return false
		}
		return sp.SupportsEndpointKey(key)
	}
	// 内置适配器走与人工绑定校验同一个判定（能力矩阵 ∩ 端点实现）。
	pr := relay.ProbeEndpointPath(key)
	if !pr.Known {
		return false
	}
	return relay.AdapterSatisfiesProbe(adapterID, pr)
}

// AdapterSatisfiesModality 判断某适配器能否服务该模态（绑定面板 fit.modality_ok 的数据源）。
//
// 只按 adapter_id 聚合，与渠道实例无关：能力只跟适配器有关。
func AdapterSatisfiesModality(tx *gorm.DB, adapterID, modality string) bool {
	return adapterSatisfiesModality(tx, adapterID, modality)
}

// AdapterCoversEndpoint 判断某适配器能否承接端点（绑定面板 fit.missing_endpoints 的数据源）。
//
// 只按 adapter_id 聚合，与渠道实例无关。
func AdapterCoversEndpoint(tx *gorm.DB, adapterID, key string) bool {
	return adapterCovers(tx, adapterID, key)
}

// ApplyBindingsTx 是「整组替换模型绑定」的**唯一**写入口（面板与 AI apply 共用）。
//
// 与旧 ReplaceBindingsTx 的关键差别：**差量落库**。同一事务内比对当前集合，
// 缺的插、多的硬删、改的 UPDATE，未变化的行一个字节都不动 —— created_at 与
// 自增 id 在未变化的行上保持不变，任何基于行身份的 CAS（AI 提案的乐观锁）不失效。
//
// 流程（顺序刻意固定）：
//  1. CAS 即版本推进：一条 UPDATE ... WHERE version=?，RowsAffected=0 即 409。
//     用不着 SELECT ... FOR UPDATE，与 UpdateTx / SetEnabledTx 同一手法。
//  2. 读当前集合，交给 NormalizeReplace（七条判据全在里面，不复制）。
//  3. 差量落库。
//
// 返回归一后的最终集合（含归一后的 weight/priority）与新版本号。
func ApplyBindingsTx(tx *gorm.DB, m *model.Model, expectVersion int, items []Binding) ([]Binding, []BindingNote, error) {
	if m == nil {
		return nil, nil, fe("bindings", "模型不存在")
	}
	// ① CAS 即版本推进；提交空集合且模型在售时同一事务自动停用（避免"启用 + 零可用"）。
	autoDisable := len(items) == 0 && m.Enabled
	updates := map[string]any{"version": gorm.Expr("version + 1"), "updated_at": time.Now()}
	if autoDisable {
		updates["enabled"] = false
	}
	res := tx.Model(&model.Model{}).
		Where("id = ? AND version = ?", m.ID, expectVersion).
		Updates(updates)
	if res.Error != nil {
		return nil, nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil, ErrVersionConflict
	}

	// ② 读当前集合 + 归一校验（判据只在 NormalizeReplace 一份）。
	// 清空全部绑定的自动停用已由上面的 CAS 落库，这里用 Enabled=false 的副本
	// 让 NormalizeReplace 按"非在售模型"口径放行；其余场景仍走严格校验。
	validatorModel := m
	if autoDisable {
		copyM := *m
		copyM.Enabled = false
		validatorModel = &copyM
	}
	out, notes, err := NormalizeReplace(tx, validatorModel, items)
	if err != nil {
		return nil, nil, err
	}

	// ③ 差量落库。
	if err := DiffBindingsTx(tx, m.ID, out); err != nil {
		return nil, nil, err
	}
	return out, notes, nil
}

// bindingEqual 判断两条绑定在业务字段上是否等价（不含 created_at / 自增 id）。
func bindingEqual(a, b Binding) bool {
	return a.ChannelID == b.ChannelID && a.AdapterID == b.AdapterID &&
		a.UpstreamModel == b.UpstreamModel &&
		a.Weight == b.Weight && a.Priority == b.Priority && a.Enabled == b.Enabled
}

// DiffBindingsTx 把归一后的集合差量落库：多的硬删、缺的插、改的 UPDATE，未变化行不动。
//
// 这是「差量落库」的唯一实现：面板 ApplyBindingsTx 与 AI apply（先 NormalizeReplace
// 再落库）共用它。校验（NormalizeReplace）与落库分离，是因为 AI apply 需要在
// 落库前先做快照（回滚用），且它的版本推进走 bumpModelVersion 而非 CAS。
//
// 硬删（Unscoped）的原因同 InsertBindingsTx：`idx_model_channel` 是普通唯一索引，
// 不含 deleted_at，软删行会占键导致随后插入 23505。
func DiffBindingsTx(tx *gorm.DB, modelID string, want []Binding) error {
	cur, err := Bindings(tx, modelID)
	if err != nil {
		return err
	}
	wantByCh := make(map[uint64]Binding, len(want))
	for _, b := range want {
		wantByCh[b.ChannelID] = b
	}
	curByCh := make(map[uint64]Binding, len(cur))
	for _, b := range cur {
		curByCh[b.ChannelID] = b
	}
	now := time.Now()

	// 删除：当前有、目标没有。
	for _, b := range cur {
		if _, ok := wantByCh[b.ChannelID]; ok {
			continue
		}
		if err := tx.Unscoped().Where("model_id = ? AND channel_id = ?", modelID, b.ChannelID).
			Delete(&model.ModelBinding{}).Error; err != nil {
			return err
		}
	}
	// 插入 / 更新：目标有。
	for _, b := range want {
		old, existed := curByCh[b.ChannelID]
		switch {
		case !existed:
			// 软删行仍占 (model_id, channel_id) 唯一索引；先物理清掉同键墓碑，
			// 否则导入/重建绑定时会撞 23505（`Bindings` 默认作用域看不到它）。
			if err := tx.Unscoped().
				Where("model_id = ? AND channel_id = ? AND deleted_at IS NOT NULL", modelID, b.ChannelID).
				Delete(&model.ModelBinding{}).Error; err != nil {
				return err
			}
			// 用 map 落库：GORM 对带 default 的列会丢 false/0。
			row := map[string]any{
				"model_id":       modelID,
				"channel_id":     b.ChannelID,
				"adapter_id":     b.AdapterID,
				"upstream_model": b.UpstreamModel,
				"weight":         b.Weight,
				"priority":       b.Priority,
				"enabled":        b.Enabled,
				"created_at":     now,
				"updated_at":     now,
			}
			if err := tx.Table("model_bindings").Create(row).Error; err != nil {
				return err
			}
		case !bindingEqual(old, b):
			if err := tx.Model(&model.ModelBinding{}).
				Where("model_id = ? AND channel_id = ?", modelID, b.ChannelID).
				Updates(map[string]any{
					"adapter_id":     b.AdapterID,
					"upstream_model": b.UpstreamModel,
					"weight":         b.Weight,
					"priority":       b.Priority,
					"enabled":        b.Enabled,
					"updated_at":     now,
				}).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// InsertBindingsTx 仅用于**创建期**插入模型绑定（CreateTx 唯一调用方）。
//
// **必须硬删**（Unscoped）：`idx_model_channel` 是 (model_id, channel_id) 上的
// 普通唯一索引，不含 deleted_at 条件 —— 软删的行仍然占着键，随后插入同一对
// 必然 23505。历史上这条让"替换绑定"与"回滚提案"100% 失败。
//
// 已有模型上的"整组替换"**禁止**用本函数（它会硬删重建，行身份全变），
// 必须走 ApplyBindingsTx 的差量落库。
func InsertBindingsTx(tx *gorm.DB, modelID string, items []Binding) error {
	if err := tx.Unscoped().Where("model_id = ?", modelID).
		Delete(&model.ModelBinding{}).Error; err != nil {
		return err
	}
	now := time.Now()
	for _, b := range items {
		// 用 map 落库：GORM 对带 default 的列会丢 false/0。
		row := map[string]any{
			"model_id":       modelID,
			"channel_id":     b.ChannelID,
			"adapter_id":     b.AdapterID,
			"upstream_model": b.UpstreamModel,
			"weight":         b.Weight,
			"priority":       b.Priority,
			"enabled":        b.Enabled,
			"created_at":     now,
			"updated_at":     now,
		}
		if err := tx.Table("model_bindings").Create(row).Error; err != nil {
			return err
		}
	}
	return nil
}

// CountUsableBindings 统计「绑定启用且渠道启用」的条数 —— 模型能否被路由的硬条件。
//
// 为什么必须同时看两张表：绑定表的 enabled 只表达"运营勾了这条"，
// 真正决定能不能路由的是渠道状态。只数绑定会把「渠道已停用」的模型算成可用，
// 于是启用成功、目录显示在售、调用必然 503（这就是 P0-13 的原始症状）。
//
// 两个 deleted_at 都要判，且含义不同：
//   - `b.deleted_at IS NULL`：绑定行是软删表，删过的行还在库里；
//   - `c.deleted_at IS NULL`：渠道被**软删**时 `channels` 行仍在，不加这一条
//     这个 JOIN 会把它算成"可用渠道"——模型显示可路由、实际永远选不中。
//     只有被硬删的渠道才靠 JOIN 自然消失。
func CountUsableBindings(tx *gorm.DB, modelID string) (int64, error) {
	// 走与列表同一个计数实现：判据（启用绑定 ∩ 启用渠道 ∩ 两个 deleted_at）
	// 只写一次。两份 SQL 各自演进时，"列表说 1 条可用、启用闸门说 0"迟早发生。
	st, err := bindingStatsTx(tx, []string{modelID})
	if err != nil {
		return 0, err
	}
	return st[modelID].Usable, nil
}

// BindingStat 是一个模型的绑定计数（两个数回答两个不同的问题）。
type BindingStat struct {
	// Usable 是**可路由**的条数（启用绑定 ∩ 启用渠道 ∩ 两个 deleted_at）。
	// 目录、启用闸门、绑定保存后的回显都用它。
	Usable int64
	// Total 是绑定行数（含停用渠道；认领渠道上也可能有停用绑定）。
	//
	// 为什么必须单独给：出厂渠道本身是停用的，Usable 恒 0；只看 Usable 时
	// "从来没绑过"与"绑了但线路不可用"都是 0，列表只能显示同一个词，运营无法判断
	// 该去建绑定还是去启用渠道。
	Total int64
}

// bindingStatsTx 是「绑定计数」的唯一 SQL 实现（单模型与批量共用）。
//
// JOIN 不带 status 条件、只靠 FILTER 区分：Total 必须包含停用渠道上的绑定，
// 否则"绑了没启用"仍然看不见。
func bindingStatsTx(tx *gorm.DB, modelIDs []string) (map[string]BindingStat, error) {
	out := map[string]BindingStat{}
	if len(modelIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ModelID string
		Usable  int64
		Total   int64
	}
	err := tx.Table("model_bindings AS b").
		Select("b.model_id AS model_id, "+
			"COUNT(*) FILTER (WHERE "+model.UsableBindingClause+") AS usable, COUNT(*) AS total",
			model.UsableBindingStatus()).
		Joins("JOIN channels AS c ON c.id = b.channel_id AND c.deleted_at IS NULL").
		Where("b.deleted_at IS NULL AND b.model_id IN ?", modelIDs).
		Group("b.model_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ModelID] = BindingStat{Usable: r.Usable, Total: r.Total}
	}
	return out, nil
}

// BindingStats 是管理台列表用的批量入口（一次查一批，判据同上）。
func BindingStats(tx *gorm.DB, modelIDs []string) (map[string]BindingStat, error) {
	return bindingStatsTx(tx, modelIDs)
}

// BoundChannel 是一个模型已绑定的渠道（含不可路由）。
type BoundChannel struct {
	ChannelID uint64
	Usable    bool
}

// BoundChannels 批量返回每个模型已绑定的渠道（含不可路由），供管理台列表展示图标。
//
// 与 bindingStatsTx 同口径：JOIN channels 且 c.deleted_at IS NULL，因此
// len(result[modelID]) 必须等于 BindingStat.Total；两者不能各用一套 JOIN。
// 渠道名称/图标不在这里下发 —— 渠道实体唯一来源是渠道列表，避免复制第二份。
func BoundChannels(tx *gorm.DB, modelIDs []string) (map[string][]BoundChannel, error) {
	out := map[string][]BoundChannel{}
	if len(modelIDs) == 0 {
		return out, nil
	}
	const q = `
SELECT b.model_id AS model_id, b.channel_id AS channel_id,
       CASE WHEN ` + model.UsableBindingClause + ` THEN true ELSE false END AS usable
FROM model_bindings AS b
JOIN channels AS c ON c.id = b.channel_id AND c.deleted_at IS NULL
WHERE b.deleted_at IS NULL AND b.model_id IN ?
ORDER BY usable DESC, c.id ASC`
	var rows []struct {
		ModelID   string
		ChannelID uint64
		Usable    bool
	}
	if err := tx.Raw(q, model.UsableBindingStatus(), modelIDs).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ModelID] = append(out[r.ModelID], BoundChannel{ChannelID: r.ChannelID, Usable: r.Usable})
	}
	return out, nil
}

// SetBindingEnabledTx 启停单条绑定。
//
// **停用前必须按 NormalizeReplace 的同一套规则判一次**：这条函数是 AI 提案
// OpDisable 的唯一落点，以前它只做 UPDATE，于是 AI 可以把一个在售模型的
// 最后一条启用绑定停掉 —— 模型 enabled 仍为 true、目录消失、管理台显示"已启用"。
// 人工路径（绑定面板的 ApplyBindingsTx）一直有这个保护，两条入口不能给不同答案。
//
// 不复制判据（比如自己写 CountUsableBindings > 1）：那条在"目标绑定本来就停用"
// 时会算错（幂等重复停用会被误拒）。构造 remaining 交给 NormalizeReplace，
// 判据只有一份。
func SetBindingEnabledTx(tx *gorm.DB, modelID string, channelID uint64, enabled bool) error {
	if !enabled {
		if err := ensureNotLastUsableBinding(tx, modelID, channelID); err != nil {
			return err
		}
	}
	res := tx.Model(&model.ModelBinding{}).
		Where("model_id = ? AND channel_id = ?", modelID, channelID).
		Updates(map[string]any{"enabled": enabled, "updated_at": time.Now()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fe("bindings", "模型 %s 没有绑定到渠道 #%d", modelID, channelID)
	}
	return nil
}

// ensureNotLastUsableBinding 阻止"把在售模型改成零可用"，判据与人工路径同源。
//
// 模型已停用（enabled=false）时直接放行：那时"零可用"是合法状态
// （NormalizeReplace 的规则 ⑥ 也只在 m.Enabled 时拦）。
func ensureNotLastUsableBinding(tx *gorm.DB, modelID string, channelID uint64) error {
	m, err := GetTx(tx, modelID)
	if err != nil {
		return err
	}
	if !m.Enabled {
		return nil
	}
	cur, err := Bindings(tx, modelID)
	if err != nil {
		return err
	}
	remaining := make([]Binding, 0, len(cur))
	for _, b := range cur {
		if b.ChannelID == channelID {
			b.Enabled = false
		}
		remaining = append(remaining, b)
	}
	// 只取错误：告警（BindingNote）属于"能保存但可能跑不通"，与这里的拦截无关。
	_, _, err = NormalizeReplace(tx, m, remaining)
	return err
}

// Bindings 读取模型的当前绑定（按渠道路径稳定排序）。
func Bindings(tx *gorm.DB, modelID string) ([]Binding, error) {
	var rows []model.ModelBinding
	if err := tx.Where("model_id = ?", modelID).
		Order("channel_id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Binding, 0, len(rows))
	for _, r := range rows {
		out = append(out, Binding{
			ChannelID: r.ChannelID, AdapterID: r.AdapterID, UpstreamModel: r.UpstreamModel,
			Weight: r.Weight, Priority: r.Priority, Enabled: r.Enabled,
		})
	}
	return out, nil
}

// checkImageAsyncBinding 是图片 async 的第二道保存闸门。
// 只看 models.endpoints 不够：空端点按模态派生，不能证明异步能力。
func checkImageAsyncBinding(tx *gorm.DB, m *model.Model, byID map[uint64]channelRow, items []Binding) error {
	if m.Modality != "image" {
		return nil
	}
	var row model.ModelContract
	if err := tx.First(&row, "model_id = ?", m.ID).Error; err != nil {
		return nil
	}
	payload, err := contract.DecodePayload(row.Payload)
	if err != nil || payload.Capabilities.Async == nil || !*payload.Capabilities.Async {
		return nil
	}
	anyImage := false
	for _, b := range items {
		if !b.Enabled {
			continue
		}
		ch, ok := byID[b.ChannelID]
		if !ok || ch.Status != model.ChannelStatusEnabled {
			continue
		}
		adapterID := model.EffectiveAdapterID(b.AdapterID, ch.AdapterID)
		if !adapterSatisfiesModality(tx, adapterID, m.Modality) {
			continue
		}
		anyImage = true
		if relay.TaskEndpointSupported(adapterID, "images/generations") {
			return nil
		}
	}
	// 没有任何启用绑定能承接 image 模态：属于“管理员已确认”的不支持组合，
	// 由绑定告警负责，不在 async 专属闸门再拦一次。
	if !anyImage {
		return nil
	}
	return fe("bindings", "该模型声明了图片 async，但没有启用的绑定渠道支持 images/generations；请先绑定支持异步的渠道")
}
