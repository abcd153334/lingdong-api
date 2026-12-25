package presets

import (
	"encoding/json"
	"errors"
	"fmt"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/logger"
	channelsvc "lingdong-api/internal/service/channel"
	"lingdong-api/internal/service/contractderive"
	"lingdong-api/internal/service/modelcfg"
	"reflect"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func Seed(gdb *gorm.DB) error {
	if !conf.EnvConfig().BuiltinPresets {
		return nil
	}
	groups := presetGroups()
	// 先校验声明再写库：拼错一个 vendor / 计价方式，应该在启动时报出组名，
	// 而不是写了一半才被 modelcfg 拒掉（那时已留下部分行）。
	for _, g := range groups {
		if err := g.validate(); err != nil {
			return fmt.Errorf("内置预设声明不合法(%s): %w", g.MarkerKey, err)
		}
	}
	// 逐组独立事务：一组写坏不该把另一组也已写好的内容回滚掉（两组互不依赖）。
	// 但错误必须全部带出去 —— 预设写不进去时服务要停下，否则运营看到的是一份缺模型的列表。
	var errs []error
	for _, g := range groups {
		if err := seedGroup(gdb, g); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", g.MarkerKey, err))
			continue
		}
		if err := fillDeepSeekContextWindow(gdb, g); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", g.MarkerKey, err))
		}
	}
	return errors.Join(errs...)
}

// deepSeekPresetMarkerKey 出厂 DeepSeek 预设组标记。
const deepSeekPresetMarkerKey = "builtin_presets.deepseek"

// fillDeepSeekContextWindow 把本组出厂声明的 context_window 补到仍为 0 的存量模型行。
// 出厂预设「只补不改」不会更新已存在模型的 context_window 列，仅在本组 1M 窗口调整
// 场景下补齐空值（含升级前已被运营设为非零的行绝不覆盖；软删行由 GORM 默认过滤不复活），
// 并在实际写入后重编译契约。保持幂等：第二次启动 RowsAffected=0 直接跳过。
func fillDeepSeekContextWindow(gdb *gorm.DB, g presetGroup) error {
	if g.MarkerKey != deepSeekPresetMarkerKey {
		return nil
	}
	for _, preset := range g.Models {
		if preset.ContextWindow <= 0 {
			continue
		}
		res := gdb.Model(&model.Model{}).
			Where("id = ? AND context_window = 0", preset.ID).
			Update("context_window", preset.ContextWindow)
		if res.Error != nil {
			return fmt.Errorf("db: 补齐内置模型 %s 上下文窗口失败: %w", preset.ID, res.Error)
		}
		if res.RowsAffected == 0 {
			continue
		}
		if _, _, rerr := contractderive.Rebuild(gdb, preset.ID, 0); rerr != nil {
			logger.L().Warn("补齐上下文窗口后契约编译失败", zap.String("model", preset.ID), zap.Error(rerr))
		}
	}
	return nil
}

// seedGroup 写入/补齐一组预设。
//
// 版本语义：marker 里的 version 落后时走「只补不改」——只插入缺失的模型与绑定，
// 绝不 UPDATE 运营已改过的行（出厂骨架是参考，不是每次启动都覆盖一遍的模板）。
//
// 唯一例外是**结构事实的空值**：`endpoints` / `capabilities` 为 NULL 时用出厂定义补齐
// （见 convergeIdentity）。那不是覆盖运营的决定，而是补上旧版本写入时还不存在的列 ——
// 补完这一行才既能进文档、又能存绑定。
func seedGroup(gdb *gorm.DB, g presetGroup) error {
	mk, found, err := readMarker(gdb, g.MarkerKey)
	if err != nil {
		return err
	}
	if found && mk.Version >= g.Version {
		return nil
	}

	siblings := siblingGroupCount(g)
	err = gdb.Transaction(func(tx *gorm.DB) error {
		// ① 先占位再工作：多副本同时启动时只有一行能插入成功。
		//    占位版本写 0（不是目标版本）：事务失败回滚后不会留下"标记在、行不在"。
		claim := model.SystemConfig{
			Key:   g.MarkerKey,
			Value: model.MustJSON(presetMarker{Version: 0}),
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim).Error; err != nil {
			return fmt.Errorf("db: 内置预设标记写入失败(%s): %w", g.MarkerKey, err)
		}
		// ② 锁住标记行再读版本：并发的第二个副本会等第一个提交，然后看到新版本直接返回。
		var row model.SystemConfig
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("key = ?", g.MarkerKey).First(&row).Error; err != nil {
			return fmt.Errorf("db: 读取内置预设标记(%s)失败: %w", g.MarkerKey, err)
		}
		var mk presetMarker
		_ = json.Unmarshal(row.Value, &mk)
		if mk.Version >= g.Version {
			return nil
		}

		// ③ 供应商：先按 ID、再按名字（复用运营已建的同一家）、最后才新建。
		vendorIDs, err := upsertPresetVendors(tx, g)
		if err != nil {
			return err
		}

		// ④ 渠道（八态匹配，见 resolveGroupChannel）必须在模型之前：
		//    模型与绑定要同事务创建，绑定需要 channel_id。
		ch, adopted, skipReason, err := resolveGroupChannel(tx, g, siblings)
		if err != nil {
			return err
		}
		if adopted && ch != nil {
			// 认领运营行：只补标记，不改任何业务字段。
			if err := tx.Model(&model.Channel{}).Where("id = ?", ch.ID).
				Update("preset_group", g.RowGroup()).Error; err != nil {
				return fmt.Errorf("db: 认领渠道 #%d 失败: %w", ch.ID, err)
			}
		}

		// ⑤ 模型 + 绑定。只处理**尚不存在**的模型（软删墓碑也跳过：删除是明确意图）。
		models, err := createPresetModels(tx, g, ch, vendorIDs, adopted)
		if err != nil {
			return err
		}

		// ⑥ 收尾：渠道没匹配上时**不升版**（否则这次失败会被记成"已完成"，
		//    补好渠道后重启也不会再补绑定）。模型行已经建好，下次只补绑定。
		if ch == nil {
			return finishWithoutChannel(tx, g, mk, skipReason)
		}

		// ⑦ 标记升版：成功路径才写目标版本（前六步任一失败都会整体回滚）。
		if err := writeMarker(tx, g.MarkerKey, presetMarker{
			Version: g.Version,
			At:      time.Now().UTC().Format(time.RFC3339),
		}); err != nil {
			return err
		}

		logger.L().Warn("已写入内置预设（模型与渠道停用，出厂渠道上的绑定已启用）",
			zap.String("group", g.MarkerKey),
			zap.String("adapter", g.Channel.AdapterID),
			zap.Int("models_new", len(models)),
			zap.String("channel", ch.BaseURL),
			zap.Bool("binding_enabled", shouldEnableFactoryBinding(ch, g, adopted)),
			zap.String("note", "价目为参考值：启用前请在管理台逐档核定"))
		return nil
	})
	if err != nil {
		return err
	}
	// 种子写完必须落一份初始能力规则并编译：内置模型出厂即带建议值，管理员可再修改。
	for _, preset := range g.Models {
		var m model.Model
		if err := gdb.First(&m, "id = ?", preset.ID).Error; err != nil {
			continue
		}
		facts, ferr := contractderive.Collect(gdb, m.ID)
		if ferr != nil {
			logger.L().Warn("读取内置模型绑定事实失败", zap.String("model", m.ID), zap.Error(ferr))
			continue
		}
		rules := contractderive.SuggestRules(m, facts)
		// Caps 覆盖只对 Ark 与音乐组启用：现网导出的其他组 Caps 是不完整的展示子集
		// （例如只写 t2i），直接覆盖会把 SuggestRules 从绑定事实推出的 i2i 关掉。
		if g.MarkerKey == arkPresetMarkerKey {
			rules = contractderive.ApplyCaps(rules, preset.Caps)
		} else if rules.Kind == "music" {
			// 音乐组（duomi）的 Caps 只有 music/lyrics 两项，语义完整。
			rules = contractderive.ApplyCaps(rules, preset.Caps)
		}
		// Capability 是逐字段的显式事实，与分组无关：只覆盖声明了的项
		// （参考素材上限 / 张数 / 画幅 / 像素 / 质量 / 时长），不触碰其他规则。
		applyPresetCapability(&rules, preset.Capability)
		raw, merr := json.Marshal(rules)
		if merr != nil {
			continue
		}
		extra := []byte("[]")
		if len(preset.ExtraParams) > 0 {
			if b, xerr := json.Marshal(preset.ExtraParams); xerr == nil {
				extra = b
			}
		}
		existing, existingExtra, ver, cerr := contractderive.LoadConfig(gdb, m.ID)
		switch {
		case cerr != nil:
			logger.L().Warn("读取内置模型能力规则失败", zap.String("model", m.ID), zap.Error(cerr))
			continue
		case ver == 0:
			if _, serr := contractderive.SaveConfig(gdb, m.ID, raw, extra, 0, nil); serr != nil {
				logger.L().Warn("写入内置模型能力规则失败", zap.String("model", m.ID), zap.Error(serr))
				continue
			}
		case preset.Capability != nil || len(preset.ExtraParams) > 0 || g.MarkerKey == arkPresetMarkerKey:
			// 同 ID 模型可能先被另一组建过（跨组共享）。后组只补绑定、不重建规则，
			// 于是它显式声明的能力（参考素材/画幅/质量/时长）会被“只补不改”丢掉。
			// 这里把本组声明的覆盖项合并进既有规则，未声明的部分原样保留。
			// Ark 的 Caps 是逐条对照官方文档维护的完整集合，共享模型（Seedance 2.0）
			// 必须由它补齐 first_last / video_audio / native，否则契约会缺能力。
			orig, _ := json.Marshal(existing)
			if g.MarkerKey == arkPresetMarkerKey {
				existing = contractderive.ApplyCaps(existing, preset.Caps)
			}
			mergePresetCapability(&existing, preset.Capability)
			merged, merr := json.Marshal(existing)
			if merr != nil {
				continue
			}
			// 额外参数同样按 key 合并：补齐预设新增键，但不覆盖运营已有内容。
			mergedExtra := mergeExtraParams(existingExtra, preset.ExtraParams)
			// 合并结果与原值等价时不写：每次启动都写一遍会让几十个模型各多一次
			// 跨机房往返，而内容一个字节都没变。
			if jsonSame(merged, orig) && jsonSame(mergedExtra, existingExtra) {
				break
			}
			if _, serr := contractderive.SaveConfig(gdb, m.ID, merged, mergedExtra, 0, nil); serr != nil {
				logger.L().Warn("合并内置模型能力规则失败", zap.String("model", m.ID), zap.Error(serr))
				continue
			}
		}
		if _, _, rerr := contractderive.Rebuild(gdb, m.ID, 0); rerr != nil {
			logger.L().Warn("内置模型契约编译失败", zap.String("model", m.ID), zap.Error(rerr))
		}
	}
	return nil
}

// mergeExtraParams 把预设新增的额外参数按 key 合并进既有配置：只追加缺失键，
// 不覆盖运营已改过的同名项；既有内容为空时直接采用预设定义。
func mergeExtraParams(existingRaw []byte, preset []modelcontract.ParamElement) []byte {
	if len(preset) == 0 {
		if len(existingRaw) == 0 {
			return []byte("[]")
		}
		return existingRaw
	}
	var current []modelcontract.ParamElement
	if len(existingRaw) > 0 {
		if err := json.Unmarshal(existingRaw, &current); err != nil {
			current = nil
		}
	}
	have := make(map[string]bool, len(current))
	for _, p := range current {
		have[p.Key] = true
	}
	changed := false
	for _, p := range preset {
		if strings.TrimSpace(p.Key) == "" || have[p.Key] {
			continue
		}
		current = append(current, p)
		have[p.Key] = true
		changed = true
	}
	if !changed && len(existingRaw) > 0 {
		return existingRaw
	}
	raw, err := json.Marshal(current)
	if err != nil {
		return existingRaw
	}
	return raw
}

// jsonSame 比较两段 JSON 的语义（键序、空白、nil 与空集合的差异都不算变化）。
//
// 用于「这次重启要不要重写配置」：解析失败时退回字节比较，宁可多写一次，
// 也不能把「其实是同一份配置」误判成已变化。
func jsonSame(a, b []byte) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return string(a) == string(b)
	}
	return reflect.DeepEqual(av, bv)
}

// nextMarkerOnSkip 决定「渠道没匹配上」时标记该怎么写（纯函数，可单测）。
//
// 返回 giveUp=true 表示已到重试上限：此时才把版本推到目标值（停止自动重试）。
// 未到上限时**保持原版本**——这正是"这次失败不会被记成已完成"的关键。
func nextMarkerOnSkip(prev presetMarker, targetVersion int, reason string) (next presetMarker, giveUp bool) {
	attempts := prev.Attempts + 1
	if attempts >= presetRetryLimit {
		return presetMarker{Version: targetVersion, Attempts: attempts, Pending: reason}, true
	}
	return presetMarker{Version: prev.Version, Attempts: attempts, Pending: reason}, false
}

// finishWithoutChannel 处理「渠道没匹配上」的收尾：累计失败次数、留下原因，不升版。
//
// 必须 **return nil（提交事务）**：模型行要留下（下次只补绑定），而且匹配失败是
// 运营配置问题，不该让整个服务启动失败（Seed 的错误会让进程退出）。
func finishWithoutChannel(tx *gorm.DB, g presetGroup, prev presetMarker, reason string) error {
	next, giveUp := nextMarkerOnSkip(prev, g.Version, reason)
	if err := writeMarker(tx, g.MarkerKey, next); err != nil {
		return err
	}
	if giveUp {
		// 到顶：写目标版本，停止自动重试，把原因留在标记里等人工处理。
		// 不写目标版本会每次启动重跑一遍匹配 —— 像"渠道名被别的适配器占用"
		// 这种原因不会自己变好，重跑只是刷日志。
		logger.L().Warn("内置预设放弃自动绑定渠道（已重试到上限），请手工处理",
			zap.String("group", g.MarkerKey),
			zap.String("adapter", g.Channel.AdapterID),
			zap.String("reason", reason),
			zap.Int("attempts", next.Attempts),
			zap.String("action", "在渠道页手工建/认领渠道，再到模型页绑定；或改渠道名后重启"))
		return nil
	}
	logger.L().Warn("内置预设本次未绑定渠道，下次启动重试",
		zap.String("group", g.MarkerKey),
		zap.String("adapter", g.Channel.AdapterID),
		zap.String("reason", reason),
		zap.Int("attempts", next.Attempts),
		zap.Int("limit", presetRetryLimit))
	return nil
}

// presetRetryLimit 是"渠道匹配失败"的最大重试次数。
//
// 上限的意义：像"渠道名被另一个适配器占用"这类原因不会自己变好，无限重试会让
// 每次启动都白跑一遍匹配 + 刷一条日志。到顶后写目标版本并留下 Pending，等人工处理。
const presetRetryLimit = 3

// readMarker 读取组标记（不存在 = 零值/false）。
func readMarker(gdb *gorm.DB, key string) (presetMarker, bool, error) {
	var row model.SystemConfig
	err := gdb.Where("key = ?", key).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return presetMarker{}, false, nil
	}
	if err != nil {
		return presetMarker{}, false, fmt.Errorf("db: 读取内置预设标记(%s)失败: %w", key, err)
	}
	var v presetMarker
	_ = json.Unmarshal(row.Value, &v)
	return v, true, nil
}

// writeMarker 覆盖写组标记（只写这三个字段，不碰其它键）。
func writeMarker(tx *gorm.DB, key string, mk presetMarker) error {
	val := model.MustJSON(mk)
	if err := tx.Model(&model.SystemConfig{}).Where("key = ?", key).
		Update("value", val).Error; err != nil {
		return fmt.Errorf("db: 更新内置预设标记(%s)失败: %w", key, err)
	}
	return nil
}

// 为什么不能只按 ID 查再插入：`vendors` 有 `uq_vendors_name`，运营若先手工建过
// "多米API"（ID 不同），插入会撞唯一约束 —— 那会让整个 Seed 失败、服务起不来。
// 而若直接跳过不插入，模型行的 vendor 就指向一个不存在的行：门户按 `vendors` 表投影
// 分组（pricing 的 vendorByID 取不到时名称为空），表现是"模型在，但不属于任何供应商"。
func upsertPresetVendor(tx *gorm.DB, v model.Vendor) (string, error) {
	var row model.Vendor
	err := tx.Where("id = ?", v.ID).First(&row).Error
	if err == nil {
		return row.ID, nil // 已有同 ID：不覆盖运营改过的名称/图标/颜色
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", fmt.Errorf("db: 读取内置预设供应商失败: %w", err)
	}

	err = tx.Where("name = ?", v.Name).First(&row).Error
	if err == nil {
		logger.L().Warn("内置预设复用了同名供应商（不修改其任何字段）",
			zap.String("want_id", v.ID), zap.String("got_id", row.ID), zap.String("name", row.Name))
		return row.ID, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", fmt.Errorf("db: 按名称查找内置预设供应商失败: %w", err)
	}

	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&v).Error; err != nil {
		return "", fmt.Errorf("db: 内置预设供应商写入失败: %w", err)
	}
	return v.ID, nil
}

// upsertPresetVendors 写入本组声明的全部供应商，返回「声明 ID → 实际 ID」。
//
// 实际 ID 可能与声明不同（运营先手工建了同名、ID 不同的行）：模型行的 vendor
// 必须指向实际 ID，否则门户按 vendors 投影时名称为空。
func upsertPresetVendors(tx *gorm.DB, g presetGroup) (map[string]string, error) {
	out := make(map[string]string, len(g.Vendors)+1)
	all := make([]model.Vendor, 0, len(g.Vendors)+1)
	if g.Vendor.ID != "" {
		all = append(all, g.Vendor)
	}
	all = append(all, g.Vendors...)
	for _, v := range all {
		if v.ID == "" {
			continue
		}
		id, err := upsertPresetVendor(tx, v)
		if err != nil {
			return nil, err
		}
		out[v.ID] = id
	}
	return out, nil
}

// createPresetModels 写入本组**尚不存在**的模型行（含绑定），并标记为内置。
//
// 三条规则：
//  1. 已存在的同 id 模型属于「运营自建」：不覆盖、不绑到内置渠道、不改启停；
//  2. 软删墓碑（主键仍被占）也视为"运营删过"：跳过，避免 Create 撞主键让启动失败；
//  3. 写入走 modelcfg.CreateTx（唯一写入口）：价目/规格校验、is_free 派生、
//     vendor 存在性、map 落库（不丢 enabled=false）都在那里，不在这里复刻。
func createPresetModels(tx *gorm.DB, g presetGroup, ch *model.Channel, vendorIDs map[string]string, adopted bool) ([]model.Model, error) {
	// 出厂绑定启用 = 渠道的**运行时事实** + adopted 显式否决：认领可以把一条
	// 启用且有密钥的运营渠道变成 preset_group，不能只看"归属本组"。判据见
	// shouldEnableFactoryBinding。
	enableFactoryBinding := shouldEnableFactoryBinding(ch, g, adopted)

	allIDs := make([]string, 0, len(g.Models))
	for _, m := range g.Models {
		allIDs = append(allIDs, m.ID)
	}
	var existing []struct {
		ID          string
		PresetGroup string
		Deleted     bool
	}
	if len(allIDs) > 0 {
		// Unscoped：软删行仍占主键。命中即跳过（删除是运营的明确意图，不自动复活）。
		if err := tx.Unscoped().Model(&model.Model{}).
			Select("id, preset_group, deleted_at IS NOT NULL AS deleted").
			Where("id IN ?", allIDs).Scan(&existing).Error; err != nil {
			return nil, fmt.Errorf("db: 读取既有内置同名模型失败: %w", err)
		}
	}
	// 三态：运营自建（preset_group='') → 不碰；其他预设组 → 只补本渠道的绑定；
	// 软删墓碑 → 视为运营删过，跳过。
	operatorOwned := map[string]bool{}
	presetOwned := map[string]bool{}
	for _, e := range existing {
		switch {
		case e.Deleted:
			// 跳过
		case e.PresetGroup == "":
			operatorOwned[e.ID] = true
		default:
			presetOwned[e.ID] = true
		}
	}

	created := make([]model.Model, 0, len(g.Models))
	for _, m := range g.Models {
		bw, bp := m.BindingWeight, m.BindingPriority
		if bw <= 0 {
			bw = 1
		}
		if bp <= 0 {
			bp = 1
		}
		// 空 = 与模型 ID 同名。**不在这里补成 m.ID**：补了之后库里就再也没有
		// "未配置"这个状态，运营分不清同名是默认还是显式写的；唯一回落点在
		// relay/router.go 的 selectCandidates。
		upstream := strings.TrimSpace(m.BindingUpstream)

		// 两条"模型已存在"的路径都只补一条本渠道的绑定，绝不改模型本身：
		//   - presetOwned：另一个预设组建过同 ID（如 ark 与 duomi 都提供 seedance）；
		//   - operatorOwned：运营自建。**过去这里直接 continue，于是新渠道组
		//     一个模型都绑不上** —— 用户看到的就是"适配器下没有模型"。
		//     补的绑定按渠道运行时事实决定启停；运营可随时删掉。
		if operatorOwned[m.ID] || presetOwned[m.ID] {
			if ch != nil {
				if err := addPresetBinding(tx, m.ID, ch.ID, ch.AdapterID, upstream, bw, bp, enableFactoryBinding); err != nil {
					return nil, err
				}
			}
			continue
		}

		in := presetModelInput(m, vendorIDs, g.Vendor.ID)
		// 绑定**不交给 modelcfg**：它的 NormalizeBindings 要求"至少一条启用绑定"，
		// 而模型行在出厂阶段仍是停用的。模型本身仍走唯一写入口，绑定在这里按同一张表
		// 直接落库；启用与否由 shouldEnableFactoryBinding 按渠道事实决定（见下）。
		if _, err := modelcfg.CreateTx(tx, in, nil); err != nil {
			return nil, fmt.Errorf("db: 内置模型 %s 写入失败: %w", m.ID, err)
		}
		// 行标记与模型同事务写：Seed 靠它区分「本组建的」与「运营自建」——
		// 丢了，同 ID 模型的跨组绑定就会永远缺一条（见上面的三态判断）。
		if err := tx.Model(&model.Model{}).Where("id = ?", m.ID).
			Update("preset_group", g.RowGroup()).Error; err != nil {
			return nil, fmt.Errorf("db: 标记内置模型 %s 失败: %w", m.ID, err)
		}
		if ch != nil {
			if err := addPresetBinding(tx, m.ID, ch.ID, ch.AdapterID, upstream, bw, bp, enableFactoryBinding); err != nil {
				return nil, err
			}
		}
		var row model.Model
		if err := tx.Where("id = ?", m.ID).First(&row).Error; err != nil {
			return nil, fmt.Errorf("db: 回读内置模型 %s 失败: %w", m.ID, err)
		}
		created = append(created, row)
	}
	return created, nil
}

// presetModelInput 把预设声明翻成 modelcfg 的唯一写入口入参。
//
// 出厂行**恒停用**：预置 ≠ 开通，启用是运营填完密钥后的动作。
func presetModelInput(m presetModel, vendorIDs map[string]string, defaultVendor string) modelcfg.Input {
	vendorID := m.Vendor
	if vendorID == "" {
		vendorID = defaultVendor
	}
	if actual, ok := vendorIDs[vendorID]; ok {
		vendorID = actual
	}
	mode := m.BillingMode
	if mode == "" {
		mode = model.BillingModeSpec
	}
	display, desc, icon := m.DisplayName, m.Description, m.Icon
	cw, mo := m.ContextWindow, m.MaxOutputTokens
	enabled := false
	return modelcfg.Input{
		ID: m.ID, DisplayName: &display, Description: &desc, Icon: &icon,
		Vendor: vendorID, Modality: m.Modality,
		BillingMode: mode, BillingModeSet: true, Enabled: &enabled,
		Tags: m.Tags, TagsSet: true,
		Prices: m.Prices,
		// 规格价目只在 spec 计价时整块写入；tokens/call 写零值会被当成"清空规格"。
		SpecPrices: m.Spec, SpecPricesSet: mode == model.BillingModeSpec,
		ContextWindow: &cw, MaxOutputTokens: &mo,
	}
}

// shouldEnableFactoryBinding 决定出厂绑定是否启用。
//
// 三条运行时事实缺一不可（顺序按"最便宜、最能挡住放流"排）：
//  1. adopted=false：本次认领的运营渠道一律不覆盖其既有启停决定。这一步是显式闸门，
//     不依赖"认领后内存里的 PresetGroup 还没同步"这种偶然性。
//  2. ch.PresetGroup == g.RowGroup()：归属本组。本组历史渠道（step1 命中）在此通过，
//     运营自建/别组渠道不通过。
//  3. 渠道当前停用 + 空密钥：即使一条已启用、有密钥的运营渠道被 Adopt 认领，
//     这两条也会把它挡在门外——这正是 adopted 判定曾经放流的事故场景。
//
// 结果：全新出厂渠道上的绑定启用（运营填密钥、启渠道、启模型三步即可用）；
// 认领渠道与运营自建渠道上的绑定仍停用（不污染既有分流）。
func shouldEnableFactoryBinding(ch *model.Channel, g presetGroup, adopted bool) bool {
	if ch == nil || adopted {
		return false
	}
	if ch.PresetGroup != g.RowGroup() {
		return false
	}
	if ch.Status != channelsvc.StatusDisabled {
		return false
	}
	return len(channelsvc.DecryptKeys(ch.Keys)) == 0
}

// addPresetBinding 插入一条内置绑定并写入指定启停；已存在则原样保留。
//
// 为什么 false 要"插入后补 UPDATE"：GORM 对 `default:true` 的 enabled 会把
// 结构体里的 false 写成 true（`isZero && DefaultValueInterface != nil`）。
// 但 UPDATE 只在"本次真的插入"时执行——无条件 UPDATE 会把运营在复用渠道上
// 已经改过的启停翻转回去。true 走结构体即可（非零值，不会被默认替换）。
func addPresetBinding(tx *gorm.DB, modelID string, channelID uint64, adapterID, upstream string, weight, priority int, enabled bool) error {
	b := model.ModelBinding{
		ModelID: modelID, ChannelID: channelID, AdapterID: adapterID, UpstreamModel: upstream,
		Weight: weight, Priority: priority, Enabled: enabled,
	}
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&b)
	if res.Error != nil {
		return fmt.Errorf("db: 内置绑定 %s 写入失败: %w", modelID, res.Error)
	}
	if res.RowsAffected == 0 || enabled {
		return nil
	}
	if err := tx.Model(&model.ModelBinding{}).
		Where("model_id = ? AND channel_id = ?", modelID, channelID).
		Update("enabled", false).Error; err != nil {
		return fmt.Errorf("db: 停用内置绑定 %s 失败: %w", modelID, err)
	}
	return nil
}

//  7. 全不命中 → 新建（空密钥 + 停用），并写行标记。
//
// 任何一条复用/跳过路径都**不修改**运营渠道的名称/BaseURL/密钥/状态/并发/图标；
// 认领只补 preset_group，由 seedGroup 负责。
func resolveGroupChannel(tx *gorm.DB, g presetGroup, siblings int) (ch *model.Channel, adopted bool, skipReason string, err error) {
	c := g.Channel

	// 1. 本组已认领的渠道（上一轮写过标记，或标记行丢了但行还在）。
	var own model.Channel
	err = tx.Where("preset_group = ?", g.RowGroup()).Order("id").First(&own).Error
	if err == nil {
		return &own, false, "", nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, "", fmt.Errorf("db: 查询已认领渠道失败: %w", err)
	}

	// 2. 同 adapter 的运营行（preset_group=''）；再按归一化 base 过滤。
	var rows []model.Channel
	if err := tx.Where("adapter_id = ? AND preset_group = ?", c.AdapterID, "").
		Order("id").Find(&rows).Error; err != nil {
		return nil, false, "", fmt.Errorf("db: 查询既有预设渠道失败: %w", err)
	}
	base := channelsvc.NormalizeBaseURL(c.BaseURL)
	sameBase := make([]model.Channel, 0, len(rows))
	for i := range rows {
		if base != "" && channelsvc.NormalizeBaseURL(rows[i].BaseURL) == base {
			sameBase = append(sameBase, rows[i])
		}
	}

	// 2a. 名称精确匹配：同 base 的兄弟组也能安全复用（Metaso 标准/优先）。
	for i := range sameBase {
		if sameBase[i].Name == c.Name {
			return &sameBase[i], true, "", nil
		}
	}
	// 2b. 唯一候选 + 没有兄弟组 → 视为改名。兄弟组存在时不能猜：
	//     同一 adapter+base 的多条渠道各自对应不同价目，复用会把两套配置混在一条线上。
	if len(sameBase) == 1 && siblings <= 1 {
		logger.L().Warn("内置预设复用疑似改名的渠道（不修改其任何配置）",
			zap.String("group", g.MarkerKey),
			zap.Uint64("channel_id", sameBase[0].ID),
			zap.String("want_name", c.Name),
			zap.String("got_name", sameBase[0].Name))
		return &sameBase[0], true, "", nil
	}
	if len(sameBase) > 0 {
		logger.L().Warn("内置预设跳过渠道匹配：同上游存在多条候选或兄弟组",
			zap.String("group", g.MarkerKey),
			zap.String("adapter", c.AdapterID),
			zap.String("base", c.BaseURL),
			zap.Int("candidates", len(sameBase)),
			zap.Int("siblings", siblings))
		return nil, false, "same_base_multi_candidates", nil
	}

	// 3. 名称已被别的 adapter/base 占用 → 只写模型行、不建绑定。
	var byName model.Channel
	err = tx.Where("name = ?", c.Name).Order("id").First(&byName).Error
	if err == nil {
		logger.L().Warn("内置预设渠道名已被占用（适配器/上游不同），本次只写模型行、不建绑定",
			zap.String("group", g.MarkerKey),
			zap.String("name", c.Name),
			zap.String("want_adapter", c.AdapterID),
			zap.String("got_adapter", byName.AdapterID),
			zap.String("got_base", byName.BaseURL))
		return nil, false, "channel_name_taken", nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, "", fmt.Errorf("db: 查询同名渠道失败: %w", err)
	}

	// 4. 新建：走 CreateFactoryTx（校验复用 + 空密钥 + 停用）。
	item, err := channelsvc.CreateFactoryTx(tx, channelReqOf(c))
	if err != nil {
		return nil, false, "", fmt.Errorf("db: 内置预设渠道写入失败: %w", err)
	}
	var created model.Channel
	if err := tx.Where("id = ?", item.ID).First(&created).Error; err != nil {
		return nil, false, "", fmt.Errorf("db: 回读内置预设渠道失败: %w", err)
	}
	if err := tx.Model(&model.Channel{}).Where("id = ?", created.ID).
		Update("preset_group", g.RowGroup()).Error; err != nil {
		return nil, false, "", fmt.Errorf("db: 标记内置渠道失败: %w", err)
	}
	// 内存同步：createPresetModels 拿这个对象判 shouldEnableFactoryBinding。
	// 不回读第二次——本事务刚写的只有这一列，其余字段就是上面的回读值。
	created.PresetGroup = g.RowGroup()
	return &created, false, "", nil
}

// forceDisabled 把刚插入的行**在插入之后**显式置为停用。
//
// 为什么不靠结构体字段表达：GORM 构造 INSERT 值时会（`callbacks/create.go`
// `ConvertToCreateValues`）把「零值 + 带 default 标签」的列**替换成列默认值**
// （`isZero && field.DefaultValueInterface != nil` → 用默认值）。
// `Select("*")` 只决定"列是否进入 INSERT 语句"，拦不住这层替换 ——
// 写 `Enabled: false` 落库就是 `true`，而错误永远是静默的。
// 本仓库已有两处因此绕开结构体插入（`modelcfg/write.go` 用 map、
// `relay/select_candidates_test.go` 用 map），这里没有走 map 是因为
// models 一行 20+ 列、列清单手写必然漏一列；「插入后置位」是三处里最少代码的一种。
//
// 调用方必须把作用域限定到**本次插入的行**：按表全量刷会把运营自己的行一起停掉。
func forceDisabled(tx *gorm.DB, table, cond string, args ...any) error {
	if err := tx.Table(table).Where(cond, args...).
		Update("enabled", false).Error; err != nil {
		return fmt.Errorf("db: 内置预设 %s 置停用失败: %w", table, err)
	}
	return nil
}
