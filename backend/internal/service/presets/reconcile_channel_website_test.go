package presets

import (
	"testing"

	"lingdong-api/internal/model"
)

// TestSyncBuiltinChannelWebsites 守「内置渠道官网按出厂预设校正」：
//   - preset_group 命中的行被改成出厂值（多米为推广链接）；
//   - 运营自建渠道（preset_group 为空）一行不动；
//   - 标记写入后二次启动不再执行。
func TestSyncBuiltinChannelWebsites(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := gdb.AutoMigrate(&model.DataMigration{}); err != nil {
		t.Fatalf("迁移 data_migrations 失败：%v", err)
	}

	mk := func(name, group, website string) model.Channel {
		ch := model.Channel{
			Name: name, AdapterID: "duomiapi", BaseURL: "https://duomiapi.com",
			Website: website, PresetGroup: group,
			Keys: model.MustJSON([]string{}), MultiKeyMode: "random",
			Groups: model.MustJSON([]string{"default"}), Weight: 1, Priority: 1,
			Status: model.ChannelStatusDisabled,
		}
		if err := gdb.Create(&ch).Error; err != nil {
			t.Fatalf("插入渠道失败：%v", err)
		}
		return ch
	}

	builtin := mk("多米API", "builtin.duomiapi", "https://duomiapi.com")
	manual := mk("运营渠道", "", "https://mine.example.com")

	if err := SyncBuiltinChannelWebsites(gdb); err != nil {
		t.Fatalf("校正失败：%v", err)
	}

	var got model.Channel
	if err := gdb.First(&got, builtin.ID).Error; err != nil {
		t.Fatalf("读取内置渠道失败：%v", err)
	}
	if got.Website != "https://duomiapi.com/user/register?cps=LAFb6RHT" {
		t.Fatalf("内置渠道官网应被校正，实际 %q", got.Website)
	}

	var own model.Channel
	if err := gdb.First(&own, manual.ID).Error; err != nil {
		t.Fatalf("读取自建渠道失败：%v", err)
	}
	if own.Website != "https://mine.example.com" {
		t.Fatalf("运营自建渠道不应被改，实际 %q", own.Website)
	}

	// 标记生效：二次执行不再覆盖。
	if err := gdb.Model(&model.Channel{}).Where("id = ?", builtin.ID).
		UpdateColumn("website", "https://old.example.com").Error; err != nil {
		t.Fatalf("重置失败：%v", err)
	}
	if err := SyncBuiltinChannelWebsites(gdb); err != nil {
		t.Fatalf("二次校正失败：%v", err)
	}
	if err := gdb.First(&got, builtin.ID).Error; err != nil {
		t.Fatalf("读取内置渠道失败：%v", err)
	}
	if got.Website != "https://old.example.com" {
		t.Fatalf("标记存在时不应再次执行，实际 %q", got.Website)
	}
}
