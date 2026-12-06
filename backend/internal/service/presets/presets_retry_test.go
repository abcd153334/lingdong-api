package presets

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/model"
)

// TestSeedRetriesWhenChannelUnavailable 锁住「渠道匹配失败不升版」这条出厂语义。
//
// 背景：`resolveGroupChannel` 在同名渠道被别的适配器占用时会返回 nil。旧实现
// 仍然把 marker 写成目标版本 —— 于是"这次没绑上"被记成"已完成"，运营修好渠道
// 后重启也不会再补绑定，模型永远是孤儿（列表显示「线路未启用」或「未绑定」）。
//
// 这条用例同时钉住三件事：
//  1. 失败时 version 不动、attempts 累加、原因可查；
//  2. **模型行照建**（下次只需补绑定，不必重建模型）；
//  3. 再跑一次（模拟重启）仍然重试，而不是跳过。
func TestSeedRetriesWhenChannelUnavailable(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)

	// 占住 "Grsai" 这个名字，但挂在一个不同的适配器上 —— 匹配会走
	// 「同名但 adapter/base 不同 → 跳过」分支（channel_name_taken）。
	if err := gdb.Create(&model.Channel{
		Name: "Grsai", AdapterID: "openai", BaseURL: "https://api.openai.com",
		Status: model.ChannelStatusEnabled, MultiKeyMode: "random", Weight: 1, Priority: 1,
	}).Error; err != nil {
		t.Fatalf("构造同名渠道失败: %v", err)
	}

	if err := Seed(gdb); err != nil {
		t.Fatalf("Seed 不该因为某个组匹配不上渠道而失败（那是运营配置问题）: %v", err)
	}

	readMarker := func() presetMarker {
		t.Helper()
		var row model.SystemConfig
		if err := gdb.Where("key = ?", "builtin_presets.grsai").Take(&row).Error; err != nil {
			t.Fatalf("读取 grsai 组标记失败: %v", err)
		}
		var mk presetMarker
		if err := json.Unmarshal(row.Value, &mk); err != nil {
			t.Fatalf("解析标记失败: %v", err)
		}
		return mk
	}

	mk := readMarker()
	if mk.Version != 0 {
		t.Fatalf("渠道不可用时不能升版（升版=以后永不重试），实际 version=%d", mk.Version)
	}
	if mk.Attempts != 1 {
		t.Fatalf("attempts 应为 1，实际 %d", mk.Attempts)
	}
	if mk.Pending != "channel_name_taken" {
		t.Fatalf("原因应记为 channel_name_taken，实际 %q", mk.Pending)
	}

	// 模型必须已经写入：下次重试只补绑定，不该重建模型行。
	var models int64
	if err := gdb.Model(&model.Model{}).Where("id = ?", "wan-3.0").Count(&models).Error; err != nil {
		t.Fatalf("统计模型失败: %v", err)
	}
	if models != 1 {
		t.Fatalf("模型行应照建（只是没有绑定），实际 %d 条", models)
	}
	var bindings int64
	if err := gdb.Model(&model.ModelBinding{}).Where("model_id = ?", "wan-3.0").Count(&bindings).Error; err != nil {
		t.Fatalf("统计绑定失败: %v", err)
	}
	if bindings != 0 {
		t.Fatalf("渠道没匹配上时不该有绑定，实际 %d 条", bindings)
	}

	// 模拟重启：仍然重试（version 未升），attempts 累加。
	if err := Seed(gdb); err != nil {
		t.Fatalf("第二次 Seed 失败: %v", err)
	}
	if mk2 := readMarker(); mk2.Attempts != 2 || mk2.Version != 0 {
		t.Fatalf("第二次应继续重试：version=0 attempts=2，实际 version=%d attempts=%d",
			mk2.Version, mk2.Attempts)
	}
}

// TestSeedBindsEveryModelOfGroup 是「出厂必须绑定」的正面用例。
//
// 对每一个内置组：渠道建好之后，该组声明的**每个**模型都必须有一条绑定
// （含"模型已由别的组建成"的共享 ID 路径），且绑定恒为停用。
//
// 这条用例是为了防止 A1 的三个断点回来：模型已存在就跳过、渠道没匹配上就跳过、
// 版本已升就跳过 —— 三种都会让新适配器的模型一条绑定都没有。
func TestSeedBindsEveryModelOfGroup(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)

	if err := Seed(gdb); err != nil {
		t.Fatalf("Seed 失败: %v", err)
	}

	for _, g := range builtinPresetGroups() {
		var ch model.Channel
		if err := gdb.Where("preset_group = ?", g.RowGroup()).Take(&ch).Error; err != nil {
			t.Fatalf("组 %s 的渠道应已创建: %v", g.MarkerKey, err)
		}
		if ch.Status == model.ChannelStatusEnabled {
			t.Fatalf("组 %s 的出厂渠道必须停用（空密钥，启用必然全失败）", g.MarkerKey)
		}
		for _, m := range g.Models {
			var b model.ModelBinding
			if err := gdb.Where("model_id = ? AND channel_id = ?", m.ID, ch.ID).
				Take(&b).Error; err != nil {
				t.Fatalf("组 %s 的模型 %s 没有绑定到本组渠道", g.MarkerKey, m.ID)
			}
			if !b.Enabled {
				t.Fatalf("组 %s 的模型 %s 出厂绑定必须启用（渠道停用+空密钥已是闸门）", g.MarkerKey, m.ID)
			}
		}
	}
}
