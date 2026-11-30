package presets

import (
	"encoding/json"
	"reflect"
	"testing"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

// decodeEndpointsOf 读端点列（测试用：NULL 与非法值都当空）。
func decodeEndpointsOf(t *testing.T, raw model.JSON) []string {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("端点列不是字符串数组: %v (%s)", err, string(raw))
	}
	return out
}

// 端点收敛用例守的是「老库升级」这条最容易漏的路径：
//
//	duomi 组按 2026-11-11 的定义写入时，`models.endpoints` 这一列还不存在；
//	后来种子代码开始写端点，但组的版本标记早已到目标值 —— Seed 只「缺行就创建」，
//	永远不会回头补已存在的行。结果既进不了文档，也存不了绑定（见 modelcfg 侧用例）。
//
// 修法是「升版 + 收敛」：出厂定义变了就升 version，Seed 重跑时把**本组出厂行**
// 的结构字段补齐。下面三条分别钉住：补、不越界、不覆盖。
const convergeProbeModel = "gpt-image-2.5-flare" // duomi 组的图像模型，出厂端点 images/generations

// reseedDuomi 把 duomi 组的版本标记退回上一版，让 Seed 重新走一遍本组。
func reseedDuomi(t *testing.T, gdb *gorm.DB) {
	t.Helper()
	if err := gdb.Model(&model.SystemConfig{}).
		Where("key = ?", "builtin_presets.duomiapi").
		Update("value", model.MustJSON(map[string]any{"version": 1})).Error; err != nil {
		t.Fatalf("回退预设标记失败: %v", err)
	}
	if err := Seed(gdb); err != nil {
		t.Fatalf("重新 Seed 失败: %v", err)
	}
}

// TestSeedConvergesMissingEndpoints 守「老库的出厂行会被补齐端点」。
func TestSeedConvergesMissingEndpoints(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := Seed(gdb); err != nil {
		t.Fatalf("首次 Seed 失败: %v", err)
	}

	// 造出老库的形状：本组出厂行 + 端点列为 NULL。
	if err := gdb.Model(&model.Model{}).Where("id = ?", convergeProbeModel).
		Update("endpoints", nil).Error; err != nil {
		t.Fatalf("清空端点失败: %v", err)
	}

	reseedDuomi(t, gdb)

	var row model.Model
	if err := gdb.Where("id = ?", convergeProbeModel).Take(&row).Error; err != nil {
		t.Fatalf("读取模型失败: %v", err)
	}
	want := []string{"images/generations"}
	if got := decodeEndpointsOf(t, row.Endpoints); !reflect.DeepEqual(got, want) {
		t.Fatalf("老库出厂行的端点应被出厂定义补齐：want %v, got %v", want, got)
	}
}

// TestSeedConvergeSkipsRowsOwnedByAnotherGroup 守「不越界」。
//
// 共享 ID（同一模型 ID 出现在多个组）的出厂定义是**惰性**的：
// 先写入的那组决定全局事实，后一组只补自己渠道的停用绑定。
// 如果收敛不判 preset_group，duomi 的定义就会去改 metaso/grsai 的行 —— 两套价目互撞。
func TestSeedConvergeSkipsRowsOwnedByAnotherGroup(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := Seed(gdb); err != nil {
		t.Fatalf("首次 Seed 失败: %v", err)
	}

	if err := gdb.Model(&model.Model{}).Where("id = ?", convergeProbeModel).
		Updates(map[string]any{"endpoints": nil, "preset_group": "builtin.other"}).Error; err != nil {
		t.Fatalf("改造模型归属失败: %v", err)
	}

	reseedDuomi(t, gdb)

	var row model.Model
	if err := gdb.Where("id = ?", convergeProbeModel).Take(&row).Error; err != nil {
		t.Fatalf("读取模型失败: %v", err)
	}
	if got := decodeEndpointsOf(t, row.Endpoints); len(got) != 0 {
		t.Fatalf("另一组的行不许被本组定义改写，实际被写成 %v", got)
	}
}

// TestSeedConvergeKeepsExplicitEndpoints 守「不覆盖运营已设的值」。
func TestSeedConvergeKeepsExplicitEndpoints(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := Seed(gdb); err != nil {
		t.Fatalf("首次 Seed 失败: %v", err)
	}

	explicit := []string{"images/edits"}
	if err := gdb.Model(&model.Model{}).Where("id = ?", convergeProbeModel).
		Update("endpoints", model.MustJSON(explicit)).Error; err != nil {
		t.Fatalf("写入显式端点失败: %v", err)
	}

	reseedDuomi(t, gdb)

	var row model.Model
	if err := gdb.Where("id = ?", convergeProbeModel).Take(&row).Error; err != nil {
		t.Fatalf("读取模型失败: %v", err)
	}
	if got := decodeEndpointsOf(t, row.Endpoints); !reflect.DeepEqual(got, explicit) {
		t.Fatalf("显式值不许被出厂定义覆盖：want %v, got %v", explicit, got)
	}
}
