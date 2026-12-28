package modelcfg

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/assets/brandicon"
	"lingdong-api/internal/model"
	iconsvc "lingdong-api/internal/service/icon"
)

// checkIcon 校验「本次显式提交」的图标在库里可用（见 icon.Validate）。
//
// 形状错误与对象缺失对外同一个答复：重选一张。DB 故障原样上抛（500），
// 不折成「你填错了」—— 那会让运维去反复重试一个与他无关的动作。
func checkIcon(tx *gorm.DB, raw *string) error {
	if raw == nil {
		return nil
	}
	ctx := tx.Statement.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := iconsvc.Validate(ctx, *raw); err != nil {
		if errors.Is(err, brandicon.ErrInvalid) || errors.Is(err, iconsvc.ErrNotFound) {
			return fe("icon", "图标不合法：只支持内置图标或站内上传的图片")
		}
		return err
	}
	return nil
}

// GetTx 取单个模型（默认作用域：不含软删）。
func GetTx(tx *gorm.DB, id string) (*model.Model, error) {
	var row model.Model
	if err := tx.Where("id = ?", id).Limit(1).Find(&row).Error; err != nil {
		return nil, err
	}
	if row.ID == "" {
		return nil, ErrNotFound
	}
	return &row, nil
}

// requireVendor 校验供应商分组存在。
//
// `models.vendor` 是裸字符串无外键：写一个不存在的 id 会成功落库，
// 而门户按 vendor 查显示名与主题色 —— 结果是卡片供应商名空白、分组筛选失效，
// 全程没有任何报错。只能在写入期拦。
func requireVendor(tx *gorm.DB, vendorID string) error {
	if vendorID == "" {
		return fe("vendor", "必须指定供应商分组")
	}
	var n int64
	if err := tx.Model(&model.Vendor{}).Where("id = ?", vendorID).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return fe("vendor", "供应商分组 %q 不存在，请先新建（vendor_list 可查现有分组）", vendorID)
	}
	return nil
}

// CreateTx 新建模型 + 绑定（同一事务）。
//
// 墓碑处理：models 的主键就是模型名，软删的行仍然占着主键。不物理清理的话，
// "删掉再同名重建"永远失败，而错误只是主键冲突——运营看不出原因。
func CreateTx(tx *gorm.DB, in Input, bindings []Binding) (*model.Model, error) {
	m, _, err := CreateTxWithNotes(tx, in, bindings)
	return m, err
}

// CreateTxWithNotes 与 CreateTx 相同，但把“绑定已保存、但适配器/渠道可能跑不通”的
// 非阻断告警返回给调用方。人工创建与导入需要把它并入响应 warnings。
func CreateTxWithNotes(tx *gorm.DB, in Input, bindings []Binding) (*model.Model, []BindingNote, error) {
	in.ID = trimSpace(in.ID)
	if in.ID == "" {
		return nil, nil, fe("id", "模型 ID 不能为空")
	}
	if err := requireVendor(tx, in.Vendor); err != nil {
		return nil, nil, err
	}
	// 新建必须显式给计费方式：空串会让"忘了填"变成"按 token 计费"，
	// 而音频/图像模型的正确口径是按次/按规格 —— 差别是"永久 0 元"。
	if !in.BillingModeSet {
		return nil, nil, fe("billing_mode", "新建模型必须指定计费方式（按量 / 按次 / 按规格）")
	}

	var dead model.Model
	if err := tx.Unscoped().Where("id = ? AND deleted_at IS NOT NULL", in.ID).
		Limit(1).Find(&dead).Error; err != nil {
		return nil, nil, err
	}
	if dead.ID != "" {
		if err := tx.Unscoped().Delete(&model.Model{}, "id = ?", in.ID).Error; err != nil {
			return nil, nil, err
		}
	}
	var live int64
	if err := tx.Model(&model.Model{}).Where("id = ?", in.ID).Count(&live).Error; err != nil {
		return nil, nil, err
	}
	if live > 0 {
		return nil, nil, ErrModelExists
	}

	// 绑定可以为空：提案是"建模型 + 建绑定"两条 op，第一条执行时绑定还不存在。
	// 「新建模型必须有绑定」是**提案级**规则（plan.ValidateStructure 规则 9），
	// 不是创建单行的规则。
	nb := bindings
	notes := []BindingNote{}
	if len(bindings) > 0 {
		var err error
		nb, notes, err = NormalizeBindingsWithNotes(tx, in.Modality, bindings)
		if err != nil {
			return nil, nil, err
		}
	}

	if err := checkIcon(tx, in.Icon); err != nil {
		return nil, nil, err
	}
	m, err := Build(in)
	if err != nil {
		return nil, nil, err
	}

	row := Updates(m)
	row["id"] = m.ID
	row["version"] = 1
	row["created_at"] = nowFn()
	row["updated_at"] = nowFn()
	// 用 map 落库：GORM 对 `default:true` 的 enabled 会丢 false。
	if err := tx.Table("models").Create(row).Error; err != nil {
		return nil, nil, err
	}
	if err := InsertBindingsTx(tx, m.ID, nb); err != nil {
		return nil, nil, err
	}
	m.Version = 1
	return m, notes, nil
}

// UpdateTx 更新模型（不含绑定）。expectVersion > 0 时做乐观锁。
func UpdateTx(tx *gorm.DB, in Input, expectVersion int) (*model.Model, error) {
	cur, err := GetTx(tx, in.ID)
	if err != nil {
		return nil, err
	}
	// 必须在 FillMissing 之前捕获供应商：FillMissing 会把 in.Vendor 补成库内值。
	if in.Vendor != "" && in.Vendor != cur.Vendor {
		if err := requireVendor(tx, in.Vendor); err != nil {
			return nil, err
		}
	}
	FillMissing(&in, cur)
	// 只校验本次显式提交的值：FillMissing 补出来的库内值可能指向早已被清理的
	// 图标对象，那时一次「只改价格」的保存不该整体 400。
	if in.Icon != nil && (cur.Icon != *in.Icon) {
		if err := checkIcon(tx, in.Icon); err != nil {
			return nil, err
		}
	}
	// 更新也能改 enabled：与 SetEnabledTx 共用同一道启用闸门，避免人工 PUT / AI apply
	// 把「没有任何可用绑定」的模型直接置为启用（目录在售、调用必然失败）。
	// 放在 Build 之前：未定价草稿要先得到 ErrPriceMissing，而不是 Build 的字段错误。
	if !cur.Enabled && in.Enabled != nil && *in.Enabled {
		if err := checkEnablePriceTx(tx, in.ID); err != nil {
			return nil, err
		}
		n, err := CountUsableBindings(tx, in.ID)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, ErrNoUsableBinding
		}
	}
	m, err := Build(in)
	if err != nil {
		return nil, err
	}
	updates := Updates(m)
	updates["version"] = gorm.Expr("version + 1")
	updates["updated_at"] = nowFn()

	q := tx.Model(&model.Model{}).Where("id = ?", in.ID)
	if expectVersion > 0 {
		q = q.Where("version = ?", expectVersion)
	}
	res := q.Updates(updates)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrVersionConflict
	}
	var v int
	if err := tx.Model(&model.Model{}).Where("id = ?", in.ID).
		Select("version").Scan(&v).Error; err != nil {
		return nil, err
	}
	m.Version = v
	return m, nil
}

// checkEnablePriceTx 是「启用模型」的价格闸门。
//
// UpdateTx 与 SetEnabledTx 共用：两条入口都能把 enabled 改成 true，
// 各写一份价格判断迟早会出现「PATCH 拦住、PUT 放行」的分叉。
func checkEnablePriceTx(tx *gorm.DB, id string) error {
	m, err := GetTx(tx, id)
	if err != nil {
		return err
	}
	if !PricingReady(m) {
		return ErrPriceMissing
	}
	return nil
}

// SetEnabledTx 启停模型（绑定不变）。
func SetEnabledTx(tx *gorm.DB, id string, enabled bool) error {
	// 启用前必须有一条真能路由的绑定（P0-13）。
	//
	// 这条校验放在**写之前**：写完之后再回滚虽然也能拦住，但返回给调用方的
	// 错误会变成"提交失败但字段已变"，前端刷新后状态对不上。
	//
	// 人工启停与 AI 提案 apply 都走这里 —— 两条入口共用一份判据，
	// 否则"AI 能把模型改成不可用状态"这类不一致永远只在一条路径上暴露。
	if enabled {
		// 价格完整性先于绑定：未定价草稿即使有绑定也不能上架，
		// 否则运行期会在预检阶段 400 price_not_configured，用户看到的是“模型坏了”。
		if err := checkEnablePriceTx(tx, id); err != nil {
			return err
		}
		n, err := CountUsableBindings(tx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			// 内置模型：运营明确点「启用」就是放流意图。种子期为了 C1 安全，
			// 不会自动打开认领渠道上的绑定；这里补上最后一环——只启用该模型
			// 在**同一 preset_group 的启用渠道**上的禁用绑定，不碰其他渠道。
			ok, aerr := enablePresetBindingTx(tx, id)
			if aerr != nil {
				return aerr
			}
			if ok {
				n, err = CountUsableBindings(tx, id)
				if err != nil {
					return err
				}
			}
			if n == 0 {
				return ErrNoUsableBinding
			}
		}
	}
	res := tx.Model(&model.Model{}).Where("id = ?", id).
		Updates(map[string]any{
			"enabled": enabled, "version": gorm.Expr("version + 1"), "updated_at": nowFn(),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// enablePresetBindingTx 在「显式启用内置模型」时，自动启用其出厂渠道上的禁用绑定。
//
// 为什么需要：种子期为避免「认领即放流」（C1），不会自动打开运营渠道（已启用/有密钥）
// 上的绑定。但运营随后点「启用模型」就是明确的放流意图；若仍要求先去绑定抽屉勾选，
// 就会得到「已启用模型至少需要一条可用绑定」这种拦路错误。
//
// 安全边界：
//   - 只处理 preset_group 非空的**内置模型**，运营自建模型一律不动；
//   - 优先启用**同一 preset_group 且渠道已启用**的绑定；没有时再退到任意已启用渠道上
//     现成的禁用绑定（运营手工绑定的场景）；
//   - 只启用一条（按 priority/weight 选最优），不批量放流；
//   - 找不到可启用绑定返回 false，由调用方回落到原有错误。
func enablePresetBindingTx(tx *gorm.DB, modelID string) (bool, error) {
	var m model.Model
	if err := tx.Select("id", "preset_group").Where("id = ?", modelID).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	if m.PresetGroup == "" {
		return false, nil
	}
	findDisabled := func(sameGroup bool) (*model.ModelBinding, error) {
		var b model.ModelBinding
		q := tx.Model(&model.ModelBinding{}).
			Joins("JOIN channels AS c ON c.id = model_bindings.channel_id AND c.deleted_at IS NULL").
			Where("model_bindings.model_id = ? AND model_bindings.enabled = false", modelID).
			Where("c.status = ?", model.ChannelStatusEnabled)
		if sameGroup {
			q = q.Where("c.preset_group = ?", m.PresetGroup)
		}
		err := q.Order("model_bindings.priority, model_bindings.weight DESC, model_bindings.id").
			First(&b).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return &b, err
	}
	// 优先本组出厂渠道；其次任意已启用渠道上现成的禁用绑定（运营手工绑定的场景）。
	b, ferr := findDisabled(true)
	if ferr != nil {
		return false, ferr
	}
	if b == nil {
		b, ferr = findDisabled(false)
		if ferr != nil {
			return false, ferr
		}
	}
	if b != nil {
		if uerr := tx.Model(&model.ModelBinding{}).
			Where("id = ? AND model_id = ?", b.ID, modelID).
			Update("enabled", true).Error; uerr != nil {
			return false, uerr
		}
		return true, nil
	}
	// 绑定行缺失（老库/种子中断）：补一条到本组启用渠道上的绑定。
	// 模型仍是停用态，补绑定不会产生流量；随后由用户这次「启用」动作决定放流。
	var ch model.Channel
	if cerr := tx.Where("preset_group = ? AND status = ?", m.PresetGroup, model.ChannelStatusEnabled).
		Order("id").First(&ch).Error; cerr != nil {
		if errors.Is(cerr, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, cerr
	}
	created := model.ModelBinding{
		ModelID: modelID, ChannelID: ch.ID, Weight: 1, Priority: 1, Enabled: true,
	}
	if cerr := tx.Select("*").Create(&created).Error; cerr != nil {
		return false, cerr
	}
	return true, nil
}

// TouchTx 只推进版本代际（关联数据变更后调用）。
//
// 为什么绑定变更也要 +1：绑定是"模型能不能被路由"的一部分，而 AI 提案用
// expect_version 做乐观锁。人工改了绑定却不加版本，AI 侧就会拿着过期的
// version 通过 CAS 并把绑定整体覆盖回去 —— 提案确认期间的人工改动被静默吞掉。
func TouchTx(tx *gorm.DB, id string) error {
	res := tx.Model(&model.Model{}).Where("id = ?", id).
		Updates(map[string]any{
			"version": gorm.Expr("version + 1"), "updated_at": nowFn(),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteTx 删除模型：软删模型行，并硬删绑定、契约与能力配置。
//
// 绑定必须硬删：软删行会继续占用 (model_id, channel_id) 唯一索引，
// 之后同名模型重建再绑定同一渠道会直接 23505。
// 契约与能力配置是模型的从属配置，不随软删隐藏，必须一并硬删避免孤儿行。
// 历史 tasks/usages/call_io 以模型 ID 字符串留存，不在此清理。
func DeleteTx(tx *gorm.DB, id string) error {
	res := tx.Where("id = ?", id).Delete(&model.Model{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	if err := tx.Unscoped().Where("model_id = ?", id).Delete(&model.ModelBinding{}).Error; err != nil {
		return err
	}
	if err := tx.Where("model_id = ?", id).Delete(&model.ModelContract{}).Error; err != nil {
		return err
	}
	return tx.Where("model_id = ?", id).Delete(&model.ModelCapabilityConfig{}).Error
}

// UpsertVendorTx 新建供应商分组（与人工路径同口径：ID 即小写标识，重名拒绝）。
//
// icon 走 brandicon.Normalize：AI 提案里的图标与人工提交的图标必须是同一套契约，
// 否则一份写错的 key 会安静落库，表现为门户上该供应商永远显示首字。
func UpsertVendorTx(tx *gorm.DB, id, name, color, icon string) error {
	id = trimSpace(id)
	name = trimSpace(name)
	if id == "" || name == "" {
		return fe("vendor", "供应商标识与名称必填")
	}
	if err := checkIcon(tx, &icon); err != nil {
		return err
	}
	icon, err := brandicon.Normalize(icon)
	if err != nil {
		return fe("icon", "图标不合法：只支持内置图标或站内上传的图片")
	}
	var n int64
	if err := tx.Model(&model.Vendor{}).Where("name = ?", name).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return fe("vendor", "供应商名称 %q 已存在", name)
	}
	row := map[string]any{
		"id": id, "name": name, "color": color, "icon": icon, "sort": 100, "builtin": false,
	}
	return tx.Table("vendors").Clauses(clause.OnConflict{DoNothing: true}).Create(row).Error
}
