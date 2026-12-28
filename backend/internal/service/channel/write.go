package channel

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/modelcfg"
)

// Create 新建渠道（至少 1 个密钥 + 至少 1 个分组）。
// ensureNameFree 校验渠道名未被占用（排除自身与已软删行：软删渠道的名字允许复用）。
// 为什么不用唯一索引：历史库里已存在同名渠道（实测 2 组），直接建唯一索引会失败并阻断启动；
// 应用层查重能在不改数据的前提下阻止新增重复。
func ensureNameFree(name string, selfID uint64) error {
	return ensureNameFreeTx(db.DB, name, selfID)
}

func ensureNameFreeTx(gdb *gorm.DB, name string, selfID uint64) error {
	var n int64
	q := gdb.Model(&model.Channel{}).Where("name = ?", name)
	if selfID > 0 {
		q = q.Where("id <> ?", selfID)
	}
	if err := q.Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w：%s", ErrNameExists, name)
	}
	return nil
}

func Create(req Req, base string) (*Item, error) { return CreateTx(db.DB, req, base) }

// CreateFactoryTx 创建**出厂预设**渠道：空密钥 + 强制停用。
//
// 与 CreateTx 共用全部校验（适配器/BaseURL/options/分组/重名），只放开两件事：
//   - 允许空密钥池：出厂渠道不写假密钥（假密钥会被探活判成"密钥无效"）；
//   - 落库即停用：没有任何密钥的渠道绝不能参与选路。
//
// 仅供 service/presets 调用。管理台/AI 仍走 CreateTx，它们的"至少 1 个密钥"规则不变。
func CreateFactoryTx(gdb *gorm.DB, req Req) (*Item, error) {
	req.allowEmptyKeys = true
	return createTx(gdb, req, "", true)
}

// CreateTx 在指定连接/事务上创建渠道（AI 提案 apply 用）。
//
// 只把 `db.DB` 换成参数，业务规则一行未改 —— 这一点是刻意的：
// 任何"顺手优化"都会让人工保存与 AI 应用走两条不同的校验路径。
func CreateTx(gdb *gorm.DB, req Req, base string) (*Item, error) {
	return createTx(gdb, req, base, false)
}

// createTx 是创建渠道的唯一实现；factory 只影响"初始状态"（停用）与空密钥许可。
func createTx(gdb *gorm.DB, req Req, base string, factory bool) (*Item, error) {
	if err := req.normalize(); err != nil {
		return nil, err
	}
	if err := req.resolveIcon(gdb.Statement.Context); err != nil {
		return nil, err
	}
	if err := req.validateWith(gdb, true); err != nil {
		return nil, err
	}
	// 必须用 tx 版本：同一条提案里连建两个渠道时，走 db.DB 的重名检查
	// 看不到本事务刚插入的那一行，两个同名渠道会一起通过校验。
	if err := ensureNameFreeTx(gdb, req.Name, 0); err != nil {
		return nil, err
	}
	keys, err := func() (model.JSON, error) {
		// 出厂渠道的空密钥：不能走 EncryptKeys（它要求至少一条）。
		// 写空数组而不是 NULL：与「运营有密钥但全被禁用」的存储形态一致，读侧无需特判。
		if factory && len(req.Keys) == 0 {
			return model.MustJSON([]string{}), nil
		}
		return EncryptKeys(req.Keys)
	}()
	if err != nil {
		return nil, err
	}
	groups, err := model.NewJSON(req.Groups)
	if err != nil {
		return nil, err
	}
	adapterConfig, err := normalizeAdapterConfig(req.AdapterConfig, req.AdapterID)
	if err != nil {
		return nil, err
	}
	adapterOptions, err := normalizeAdapterOptions(req.AdapterOptions, req.AdapterID)
	if err != nil {
		return nil, err
	}
	var status int16 = StatusEnabled
	if factory {
		// 出厂渠道恒停用：空密钥 + 启用 = 每次请求都失败。
		status = StatusDisabled
	}
	c := model.Channel{
		Name:           req.Name,
		Icon:           iconValue(req.Icon),
		AdapterID:      req.AdapterID,
		BaseURL:        req.BaseURL,
		Website:        stringValue(req.Website),
		Keys:           keys,
		MultiKeyMode:   req.MultiKeyMode,
		Groups:         groups,
		Weight:         req.Weight,
		Priority:       req.Priority,
		RPMLimit:       req.RPMLimit,
		MaxConcurrency: req.MaxConcurrency,
		Status:         status,
		AutoBan:        req.AutoBan,
		SwitchKeyRetry: req.SwitchKeyRetry,
		Health:         model.MustJSON(Health{}),
		AdapterConfig:  adapterConfig,
		AdapterOptions: adapterOptions,
	}
	// auto_ban 默认 true、weight 默认 1：GORM 不会把 false/0 写进 INSERT，
	// 且 Create 后会把列默认值回填到结构体——因此补写必须用 req 里的原始值。
	autoBan, weight, keyRetry := req.AutoBan, req.Weight, req.SwitchKeyRetry
	err = gdb.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&c).Error; err != nil {
			return err
		}
		return tx.Model(&model.Channel{}).Where("id = ?", c.ID).
			Updates(map[string]any{"auto_ban": autoBan, "weight": weight, "switch_key_retry": keyRetry}).Error
	})
	if err != nil {
		return nil, err
	}
	item := toItem(&c, nil, base)
	return &item, nil
}

// Update 整体替换渠道的可编辑字段（**不含密钥池**）。
//
// 密钥池只有一条写路径：`PatchKeys`（PATCH /admin/channels/:id/keys）。
// 原因：`keys` 与 `key_meta` 必须落在同一次 UPDATE 里，两个写者必然分叉成
// 两套「去重 + 属性重建 + 最后一把校验」——历史实现就是这样，
// 而"编辑页留空 = 不改"的语义又让人以为自己在追加，实际是整池替换。
func Update(id uint64, req Req, base string) (*Item, error) { return UpdateTx(db.DB, id, req, 0, base) }

// UpdateTx 在指定连接/事务上更新渠道；expectVersion>0 时做乐观锁（AI 提案 apply 用）。
//
// expectVersion==0 表示"无条件更新"：人工编辑页不传版本号（前端表单可能已经打开很久），
// 强行要求带版本会把"编辑十分钟后保存"变成一次失败的保存。
func UpdateTx(gdb *gorm.DB, id uint64, req Req, expectVersion int, base string) (*Item, error) {
	var item *Item
	err := gdb.Transaction(func(tx *gorm.DB) error {
		it, err := updateTxInner(tx, id, req, expectVersion, base)
		if err != nil {
			return err
		}
		item = it
		return nil
	})
	if err != nil {
		return nil, err
	}
	return item, nil
}

func updateTxInner(gdb *gorm.DB, id uint64, req Req, expectVersion int, base string) (*Item, error) {
	c, err := getTx(gdb, id)
	if err != nil {
		return nil, err
	}
	if err := req.normalize(); err != nil {
		return nil, err
	}
	req.baseURLChanged = req.BaseURL != c.BaseURL
	if err := req.resolveIcon(gdb.Statement.Context); err != nil {
		return nil, err
	}
	if err := req.validateWith(gdb, false); err != nil {
		return nil, err
	}
	if err := ensureNameFreeTx(gdb, req.Name, id); err != nil {
		return nil, err
	}
	groups, err := model.NewJSON(req.Groups)
	if err != nil {
		return nil, err
	}
	// 内置渠道的官网是出厂预设事实（如多米的推广链接），管理台与 API 都不允许改。
	// 必须比较现值：Patch.Merge 会复制库内 website，不比较会把所有增量更新一并拒掉。
	if c.PresetGroup != "" && req.Website != nil && *req.Website != strings.TrimSpace(c.Website) {
		return nil, &relay.ConfigError{
			Field: "website", Scope: "渠道",
			Msg: "内置渠道的官网由出厂预设固定，不支持自定义",
		}
	}
	// nil = 调用方没提供 → 保持原值（不能因为旧客户端不带该字段就把配置清掉）。
	// 显式传 null/{} 才表示清空。
	var adapterConfig model.JSON
	if req.AdapterConfig != nil {
		adapterConfig, err = normalizeAdapterConfig(req.AdapterConfig, req.AdapterID)
		if err != nil {
			return nil, err
		}
	}
	var adapterOptions model.JSON
	if req.AdapterOptions != nil {
		adapterOptions, err = normalizeAdapterOptions(req.AdapterOptions, req.AdapterID)
		if err != nil {
			return nil, err
		}
	}
	updates := map[string]any{
		"name":             req.Name,
		"adapter_id":       req.AdapterID,
		"base_url":         req.BaseURL,
		"multi_key_mode":   req.MultiKeyMode,
		"groups":           groups,
		"weight":           req.Weight,
		"priority":         req.Priority,
		"rpm_limit":        req.RPMLimit,
		"max_concurrency":  req.MaxConcurrency,
		"auto_ban":         req.AutoBan,
		"switch_key_retry": req.SwitchKeyRetry,
		// 所有写路径都要 version+1：否则提案的 CAS 永远成立，会静默覆盖他人改动。
		"version": gorm.Expr("version + 1"),
	}
	if req.AdapterConfig != nil {
		// 漏掉这行就是「编辑保存后配置不生效」——这是最容易漏的一处。
		updates["adapter_config"] = adapterConfig
	}
	if req.AdapterOptions != nil {
		// 同上：漏掉就是「改完工作流映射，保存后还是旧值」。
		updates["adapter_options"] = adapterOptions
	}
	if req.Icon != nil {
		// 同 adapter_config 一类坑：漏掉这行就是「换了图标，保存后还是旧的」。
		updates["icon"] = *req.Icon
	}
	if req.Website != nil {
		// 同上：漏掉这行就是「改了官网，保存后按钮还在跳旧站」。
		updates["website"] = *req.Website
	}
	// 换适配器必须清空私有配置。
	//
	// 旧适配器的键在新适配器解析时是未知字段（各适配器 DisallowUnknownFields），
	// 结果不是「这个键不生效」，而是**整段配置**解析失败 → 该渠道绑定的一切模型 5xx
	// （2026-11-04 多米渠道 12 个模型全挂即此形态，见 migrate_options.go）。
	// 所以无论调用方有没有传，adapter_id 变了就一律覆盖成 NULL —— 留着的旧配置一定是错的。
	if req.AdapterID != c.AdapterID {
		updates["adapter_config"] = nil
		updates["adapter_options"] = nil
	}
	q := gdb.Model(&model.Channel{}).Where("id = ?", id)
	if expectVersion > 0 {
		q = q.Where("version = ?", expectVersion)
	}
	res := q.Updates(updates)
	if res.Error != nil {
		return nil, res.Error
	}
	if expectVersion > 0 && res.RowsAffected == 0 {
		// 版本不符 = 期间被别人改过。必须明确报冲突，否则人工/AI 都以为保存成功。
		return nil, ErrConflict
	}
	// 换了适配器：原来走“本渠道适配器”的绑定要按新适配器重新解析；
	// 已经落到 openai 的兜底绑定保持不动（那是明确选择）。
	if err := recalcBindingAdaptersTx(gdb, id, c.AdapterID, req.AdapterID); err != nil {
		return nil, err
	}
	c, err = getTx(gdb, id)
	if err != nil {
		return nil, err
	}
	item := toItem(c, boundModelsByChannel(gdb, []uint64{id}, base)[id], base)
	return &item, nil
}

// recalcBindingAdaptersTx 在渠道换适配器时重算“原来走本渠道适配器”的绑定。
//
// 只处理 adapter_id = 旧渠道适配器的行：显式选择 openai 兜底的绑定不动。
// 失败返回错误，由 UpdateTx 的事务整体回滚，避免渠道已换、绑定还指向旧协议的半更新。
func recalcBindingAdaptersTx(tx *gorm.DB, channelID uint64, oldAdapter, newAdapter string) error {
	oldAdapter = strings.TrimSpace(oldAdapter)
	newAdapter = strings.TrimSpace(newAdapter)
	if oldAdapter == "" || oldAdapter == newAdapter {
		return nil
	}
	var rows []model.ModelBinding
	if err := tx.Where("channel_id = ? AND deleted_at IS NULL AND adapter_id = ?", channelID, oldAdapter).
		Find(&rows).Error; err != nil {
		return err
	}
	for _, b := range rows {
		var m model.Model
		if err := tx.Select("id", "modality").Where("id = ?", b.ModelID).First(&m).Error; err != nil {
			// 模型已删除/不可见：绑定本身很快会被清理，无需阻断渠道保存。
			continue
		}
		adapterID, _, err := modelcfg.ResolveBindingAdapter(tx, newAdapter, "", m.Modality)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.ModelBinding{}).Where("id = ?", b.ID).
			Update("adapter_id", adapterID).Error; err != nil {
			return err
		}
	}
	return nil
}

// Delete 删除渠道：单事务级联解除绑定，并自动停用失去最后可用绑定的已启用模型。
func Delete(id uint64) (*DeleteResult, error) {
	var result DeleteResult
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		var c model.Channel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&c).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return err
		}
		var modelIDs []string
		if err := tx.Model(&model.ModelBinding{}).Where("channel_id = ?", id).
			Distinct("model_id").Pluck("model_id", &modelIDs).Error; err != nil {
			return err
		}
		var unbound int64
		if err := tx.Model(&model.ModelBinding{}).Where("channel_id = ?", id).
			Count(&unbound).Error; err != nil {
			return err
		}
		result.UnboundModels = int(unbound)
		if err := tx.Unscoped().Where("channel_id = ?", id).Delete(&model.ModelBinding{}).Error; err != nil {
			return err
		}
		sort.Strings(modelIDs)
		disabled := make([]string, 0, len(modelIDs))
		for _, modelID := range modelIDs {
			var m model.Model
			if err := tx.Select("id", "enabled").Where("id = ?", modelID).Limit(1).Find(&m).Error; err != nil {
				return err
			}
			if m.ID == "" || !m.Enabled {
				continue
			}
			usable, err := modelcfg.CountUsableBindings(tx, modelID)
			if err != nil {
				return err
			}
			if usable > 0 {
				continue
			}
			if err := modelcfg.SetEnabledTx(tx, modelID, false); err != nil {
				if errors.Is(err, modelcfg.ErrNotFound) {
					continue
				}
				return err
			}
			disabled = append(disabled, modelID)
		}
		result.DisabledModels = disabled
		return tx.Where("id = ?", id).Delete(&model.Channel{}).Error
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// SetStatus 手动启停（仅允许 1 启用 / 2 手动禁用；自动禁用由 S11 熔断写 3）。
func SetStatus(id uint64, status int, base string) (*Item, error) {
	return SetStatusTx(db.DB, id, status, base)
}

// SetStatusTx 在指定连接/事务上启停渠道（AI 提案 apply 用）。
func SetStatusTx(gdb *gorm.DB, id uint64, status int, base string) (*Item, error) {
	if status != StatusEnabled && status != StatusDisabled {
		return nil, fmt.Errorf("channel: 非法状态 %d", status)
	}
	c, err := getTx(gdb, id)
	if err != nil {
		return nil, err
	}
	if status == StatusEnabled {
		// 三种"启用了也一把都用不了"的形态必须在源头拦住，且文案要指向不同的动作：
		//
		// 放行的后果是一串无法自愈的连锁反应：每次请求都在 PickKey 处失败 →
		// 记渠道健康 → 10 次内自锁熔断（status=3）→ 模型从目录里消失；
		// 而熔断恢复探测同样要先拿到 key，于是永远探不通，只能人工改库。
		total, enabled, broken := keyStats(c)
		switch {
		case total == 0:
			return nil, &relay.ConfigError{Field: "keys", Scope: "渠道", Msg: "请先填写 API KEY 再启用"}
		case enabled == 0 && broken > 0:
			return nil, &relay.ConfigError{Field: "keys", Scope: "渠道",
				Msg: "全部密钥无法解密（加密主密钥可能已变更），请重新填写 API KEY 后再启用"}
		case enabled == 0:
			return nil, &relay.ConfigError{Field: "keys", Scope: "渠道", Msg: "全部密钥已被禁用，请至少启用一把再启用渠道"}
		}
	}
	if err := gdb.Model(&model.Channel{}).Where("id = ?", id).
		Updates(map[string]any{"status": status, "version": gorm.Expr("version + 1")}).Error; err != nil {
		return nil, err
	}
	c.Status = int16(status)
	item := toItem(c, boundModelsByChannel(gdb, []uint64{id}, base)[id], base)
	return &item, nil
}

// PatchTx 是增量更新：读现值 → 合并 → 走与人工保存完全相同的 UpdateTx。
func PatchTx(gdb *gorm.DB, id uint64, p Patch, expectVersion int, base string) (*Item, error) {
	cur, err := getTx(gdb, id)
	if err != nil {
		return nil, err
	}
	req, err := p.Merge(cur)
	if err != nil {
		return nil, err
	}
	return UpdateTx(gdb, id, req, expectVersion, base)
}
