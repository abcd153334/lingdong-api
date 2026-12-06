package contract

import (
	"testing"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/testutil"
)

// 覆盖 ParamOf 的三个分支：命中 / 未命中 / 无契约行；无 LD_TEST_DSN 时跳过。
func TestParamOfDB(t *testing.T) {
	gdb := testutil.Open(t)
	if err := gdb.AutoMigrate(&model.Model{}, &model.ModelContract{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	cleanup := func() {
		// Model 带软删除；必须 Unscoped，否则主键仍在，下一次 seed 会撞 models_pkey。
		gdb.Unscoped().Where("model_id = ?", "param-tts").Delete(&model.ModelContract{})
		gdb.Unscoped().Where("id = ?", "param-tts").Delete(&model.Model{})
	}
	cleanup()
	t.Cleanup(func() {
		db.DB = prev
		cleanup()
	})

	if err := gdb.Create(&model.Model{
		ID: "param-tts", DisplayName: "Param TTS", Modality: "audio", Enabled: true,
	}).Error; err != nil {
		t.Fatalf("seed model: %v", err)
	}
	payload := []byte(`{
		"capability":"tts",
		"capabilities":{"features":[]},
		"params":[{"key":"reference_audio","label":"参考音频","type":"string","control":"text",
			"target":{"in":"body","name":"reference_audio"}}],
		"operations":[{"shape":"audio.speech"}],
		"limits":{}
	}`)
	if err := gdb.Create(&model.ModelContract{
		ModelID: "param-tts", Version: 1, ContractHash: "sha256:test", Payload: model.JSON(payload),
	}).Error; err != nil {
		t.Fatalf("seed contract: %v", err)
	}

	got, err := ParamOf(gdb, "param-tts", "reference_audio")
	if err != nil || got == nil {
		t.Fatalf("命中参数应返回非 nil: %v / %v", got, err)
	}
	missing, err := ParamOf(gdb, "param-tts", "not_there")
	if err != nil || missing != nil {
		t.Fatalf("未声明参数应返回 nil: %v / %v", missing, err)
	}
	noContract, err := ParamOf(gdb, "missing-model", "reference_audio")
	if err != nil || noContract != nil {
		t.Fatalf("无契约行应返回 nil,nil: %v / %v", noContract, err)
	}
}
