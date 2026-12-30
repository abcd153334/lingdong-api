package presets

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	contractsvc "lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/pricing"
)

// TestReconcileQwenAudioVoiceCatalog 守 m76 校正语义：
//   - updated_by=0：只替换 voices，保留 formats/languages 与 extra_params；
//   - updated_by!=0：只追加缺失音色，保留已有项（含停用/改名）、updated_by、extra_params、updated_at；
//   - 写库后重编译契约，重复执行幂等。
func TestReconcileQwenAudioVoiceCatalog(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := gdb.AutoMigrate(&model.ModelCapabilityConfig{}, &model.ModelContract{}, &model.DataMigration{},
		&model.ModelTag{}, &model.Vendor{}); err != nil {
		t.Fatalf("迁移能力表失败: %v", err)
	}
	prevDB := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		db.DB = prevDB
		pricing.InvalidatePricingCache()
	})
	if err := Seed(gdb); err != nil {
		t.Fatalf("写入预设失败: %v", err)
	}

	oldFlashRules := `{"tts":{"voices":[{"value":"longanhuan_v3.1"}],"formats":[{"value":"mp3"}],"languages":[{"value":"zh"}]}}`
	oldFlashExtra := `[{"key":"custom_param","label":"自定义","type":"string","control":"text","target":{"in":"body","name":"custom_param"}}]`
	oldAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := gdb.Model(&model.ModelCapabilityConfig{}).
		Where("model_id = ?", "qwen-audio-3.1-tts-flash").
		Updates(map[string]any{
			"rules": oldFlashRules, "extra_params": oldFlashExtra,
			"updated_by": 0, "updated_at": oldAt, "version": 3,
		}).Error; err != nil {
		t.Fatalf("写入旧规则失败: %v", err)
	}

	oldPlusRules := `{"kind":"tts","tts":{"voices":[{"value":"longanlingxin_v3.1","label":"运营改名","enabled":false},{"value":"custom_voice"}],"formats":[{"value":"mp3"}]}}`
	oldPlusExtra := `[{"key":"keep","label":"保留","type":"string","control":"text","target":{"in":"body","name":"keep"}}]`
	if err := gdb.Model(&model.ModelCapabilityConfig{}).
		Where("model_id = ?", "qwen-audio-3.1-tts-plus").
		Updates(map[string]any{
			"rules": oldPlusRules, "extra_params": oldPlusExtra,
			"updated_by": 7, "updated_at": oldAt, "version": 5,
		}).Error; err != nil {
		t.Fatalf("写入运营规则失败: %v", err)
	}
	if err := gdb.Where("name = ?", qwenAudioReconcileMarker).Delete(&model.DataMigration{}).Error; err != nil {
		t.Fatalf("清理校正标记失败: %v", err)
	}

	if err := ReconcileQwenAudioCapabilities(gdb); err != nil {
		t.Fatalf("校正失败: %v", err)
	}

	var flash model.ModelCapabilityConfig
	if err := gdb.First(&flash, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("读取 flash 配置失败: %v", err)
	}
	if flash.UpdatedBy != 0 || flash.Version != 4 {
		t.Fatalf("flash updated_by/version = %d/%d, want 0/4", flash.UpdatedBy, flash.Version)
	}
	if !strings.Contains(string(flash.ExtraParams), "custom_param") {
		t.Fatalf("flash extra_params 应保留: %s", flash.ExtraParams)
	}
	var flashRules modelcap.Rules
	if err := json.Unmarshal(flash.Rules, &flashRules); err != nil {
		t.Fatalf("解析 flash 规则失败: %v", err)
	}
	if flashRules.Kind != "tts" {
		t.Fatalf("flash rules.kind 应回填为 tts，实际 %q", flashRules.Kind)
	}
	if len(flashRules.TTS.Voices) != 153 || flashRules.TTS.Voices[0].Value != "longanhuan_v3.1" {
		t.Fatalf("flash 音色应替换为 153 条目录音色，实际 %d 条", len(flashRules.TTS.Voices))
	}
	if len(flashRules.TTS.Formats) != 1 || flashRules.TTS.Formats[0].Value != "mp3" {
		t.Fatalf("flash formats 应保留原值: %+v", flashRules.TTS.Formats)
	}
	if len(flashRules.TTS.Languages) != 1 || flashRules.TTS.Languages[0].Value != "zh" {
		t.Fatalf("flash languages 应保留原值: %+v", flashRules.TTS.Languages)
	}
	if flashRules.TTS.Languages[0].Label != "中文（普通话）" {
		t.Fatalf("flash languages 应补全中文标签: %+v", flashRules.TTS.Languages)
	}
	var flashContract model.ModelContract
	if err := gdb.First(&flashContract, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("读取 flash 契约失败: %v", err)
	}
	if !strings.Contains(string(flashContract.Payload), "龙安欢·多语种方言女声") {
		t.Fatal("flash 契约未包含音色中文名")
	}

	var plus model.ModelCapabilityConfig
	if err := gdb.First(&plus, "model_id = ?", "qwen-audio-3.1-tts-plus").Error; err != nil {
		t.Fatalf("读取 plus 配置失败: %v", err)
	}
	if plus.UpdatedBy != 7 || plus.Version != 6 {
		t.Fatalf("plus updated_by/version = %d/%d, want 7/6", plus.UpdatedBy, plus.Version)
	}
	if !strings.Contains(string(plus.ExtraParams), "keep") {
		t.Fatalf("plus extra_params 应保留: %s", plus.ExtraParams)
	}
	if diff := plus.UpdatedAt.Sub(oldAt); diff < -time.Second || diff > time.Second {
		t.Fatalf("plus updated_at 应保留原值，差异 %v", diff)
	}
	var plusRules modelcap.Rules
	if err := json.Unmarshal(plus.Rules, &plusRules); err != nil {
		t.Fatalf("解析 plus 规则失败: %v", err)
	}
	if len(plusRules.TTS.Voices) != 5 {
		t.Fatalf("plus 音色应为 2 条已有 + 3 条追加 = 5 条，实际 %d 条", len(plusRules.TTS.Voices))
	}
	if plusRules.TTS.Voices[0].Value != "longanlingxin_v3.1" || plusRules.TTS.Voices[0].Label != "运营改名" || plusRules.TTS.Voices[0].On() {
		t.Fatalf("plus 已有音色应保留改名与停用态: %+v", plusRules.TTS.Voices[0])
	}
	if plusRules.TTS.Voices[1].Value != "custom_voice" {
		t.Fatalf("plus 自定义音色应保留: %+v", plusRules.TTS.Voices[1])
	}
	if len(plusRules.TTS.Formats) != 1 || plusRules.TTS.Formats[0].Value != "mp3" {
		t.Fatalf("plus formats 应保留原值: %+v", plusRules.TTS.Formats)
	}

	var markers int64
	if err := gdb.Model(&model.DataMigration{}).Where("name = ?", qwenAudioReconcileMarker).Count(&markers).Error; err != nil {
		t.Fatalf("查询校正标记失败: %v", err)
	}
	if markers != 1 {
		t.Fatalf("校正标记数 = %d, want 1", markers)
	}

	if err := ReconcileQwenAudioCapabilities(gdb); err != nil {
		t.Fatalf("重复校正失败: %v", err)
	}
	if err := gdb.First(&flash, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("重读 flash 配置失败: %v", err)
	}
	if flash.Version != 4 {
		t.Fatalf("重复校正不应再改版本，实际 %d", flash.Version)
	}
}

// TestReconcileQwenAudioAsrCapabilities 守 m78：修正存量 3.0 误声明的分句时间戳，
// 契约显式写出 speakerDiarization=false；运营保存过的规则不覆盖。
func TestReconcileQwenAudioAsrCapabilities(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := gdb.AutoMigrate(&model.ModelCapabilityConfig{}, &model.ModelContract{}, &model.DataMigration{},
		&model.ModelTag{}, &model.Vendor{}); err != nil {
		t.Fatalf("迁移能力表失败: %v", err)
	}
	prevDB := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		db.DB = prevDB
		pricing.InvalidatePricingCache()
	})
	if err := Seed(gdb); err != nil {
		t.Fatalf("写入预设失败: %v", err)
	}
	stale30 := `{"kind":"asr","asr":{"formats":[{"value":"mp3"}],"responseFormats":[{"value":"verbose_json"}],"timestampGranularities":[{"value":"segment"}]}}`
	if err := gdb.Model(&model.ModelCapabilityConfig{}).
		Where("model_id = ?", "qwen-audio-3.0-asr-flash").
		Updates(map[string]any{"rules": stale30, "updated_by": 0, "version": 1}).Error; err != nil {
		t.Fatalf("写入 3.0 旧规则失败: %v", err)
	}
	saved31 := `{"kind":"asr","asr":{"responseFormats":[{"value":"verbose_json"}],"speakerDiarization":true,"timestampGranularities":[{"value":"segment"}]}}`
	if err := gdb.Model(&model.ModelCapabilityConfig{}).
		Where("model_id = ?", "qwen-audio-3.1-asr-flash").
		Updates(map[string]any{"rules": saved31, "updated_by": 7, "version": 2}).Error; err != nil {
		t.Fatalf("写入 3.1 运营规则失败: %v", err)
	}
	if err := gdb.Where("name = ?", qwenAudioAsrCapabilityMarker).Delete(&model.DataMigration{}).Error; err != nil {
		t.Fatalf("清理校正标记失败: %v", err)
	}

	if err := ReconcileQwenAudioAsrCapabilities(gdb); err != nil {
		t.Fatalf("ASR 能力校正失败: %v", err)
	}

	var cfg30 model.ModelCapabilityConfig
	if err := gdb.First(&cfg30, "model_id = ?", "qwen-audio-3.0-asr-flash").Error; err != nil {
		t.Fatalf("读取 3.0 配置失败: %v", err)
	}
	var rules30 modelcap.Rules
	if err := json.Unmarshal(cfg30.Rules, &rules30); err != nil {
		t.Fatalf("解析 3.0 规则失败: %v", err)
	}
	if rules30.ASR == nil || rules30.ASR.SpeakerDiarization || len(rules30.ASR.TimestampGranularities) != 0 {
		t.Fatalf("3.0 校正后不应有说话人分离/分句时间戳: %+v", rules30.ASR)
	}
	var contract30 model.ModelContract
	if err := gdb.First(&contract30, "model_id = ?", "qwen-audio-3.0-asr-flash").Error; err != nil {
		t.Fatalf("读取 3.0 契约失败: %v", err)
	}
	var payload30 contractsvc.Payload
	if err := json.Unmarshal(contract30.Payload, &payload30); err != nil {
		t.Fatalf("解析 3.0 契约失败: %v", err)
	}
	if payload30.Capabilities.ASR == nil || payload30.Capabilities.ASR.SpeakerDiarization == nil ||
		*payload30.Capabilities.ASR.SpeakerDiarization {
		t.Fatalf("3.0 契约应显式 speakerDiarization=false: %+v", payload30.Capabilities.ASR)
	}

	var cfg31 model.ModelCapabilityConfig
	if err := gdb.First(&cfg31, "model_id = ?", "qwen-audio-3.1-asr-flash").Error; err != nil {
		t.Fatalf("读取 3.1 配置失败: %v", err)
	}
	// rules 列为 jsonb：PostgreSQL 会重排键并格式化文本，不能按原始字符串比较；
	// 语义不变即证明运营规则未被覆盖。
	var got31, want31 modelcap.Rules
	if err := json.Unmarshal(cfg31.Rules, &got31); err != nil {
		t.Fatalf("解析 3.1 配置规则失败: %v", err)
	}
	if err := json.Unmarshal([]byte(saved31), &want31); err != nil {
		t.Fatalf("解析 3.1 期望规则失败: %v", err)
	}
	if cfg31.UpdatedBy != 7 || cfg31.Version != 2 || !reflect.DeepEqual(got31, want31) {
		t.Fatalf("运营保存过的 3.1 规则不应被覆盖: updated_by=%d version=%d rules=%s",
			cfg31.UpdatedBy, cfg31.Version, cfg31.Rules)
	}
}

// TestReconcileQwenAudioParamDefaults 守 m77：重建契约补回 pitch/volume 默认值，
// 且不改能力规则/updated_by/version，重复执行幂等。
func TestReconcileQwenAudioParamDefaults(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := gdb.AutoMigrate(&model.ModelCapabilityConfig{}, &model.ModelContract{}, &model.DataMigration{},
		&model.ModelTag{}, &model.Vendor{}); err != nil {
		t.Fatalf("迁移能力表失败: %v", err)
	}
	prevDB := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		db.DB = prevDB
		pricing.InvalidatePricingCache()
	})
	if err := Seed(gdb); err != nil {
		t.Fatalf("写入预设失败: %v", err)
	}
	if err := gdb.Where("name = ?", qwenAudioParamDefaultsMarker).Delete(&model.DataMigration{}).Error; err != nil {
		t.Fatalf("清理标记失败: %v", err)
	}
	var before model.ModelCapabilityConfig
	if err := gdb.First(&before, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("读取 flash 配置失败: %v", err)
	}
	var row model.ModelContract
	if err := gdb.First(&row, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("读取 flash 契约失败: %v", err)
	}
	var payload contractsvc.Payload
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		t.Fatalf("解析 flash 契约失败: %v", err)
	}
	for i := range payload.Params {
		if payload.Params[i].Key == "pitch" || payload.Params[i].Key == "volume" {
			payload.Params[i].Default = nil
		}
	}
	raw, err := payload.Marshal()
	if err != nil {
		t.Fatalf("序列化旧契约失败: %v", err)
	}
	if err := gdb.Model(&model.ModelContract{}).
		Where("model_id = ?", "qwen-audio-3.1-tts-flash").
		Updates(map[string]any{"payload": raw, "contract_hash": "sha256:old"}).Error; err != nil {
		t.Fatalf("写入旧契约失败: %v", err)
	}

	if err := ReconcileQwenAudioParamDefaults(gdb); err != nil {
		t.Fatalf("参数默认值校正失败: %v", err)
	}

	var after model.ModelContract
	if err := gdb.First(&after, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("重读 flash 契约失败: %v", err)
	}
	var got contractsvc.Payload
	if err := json.Unmarshal(after.Payload, &got); err != nil {
		t.Fatalf("解析重编译契约失败: %v", err)
	}
	defaults := map[string]any{}
	for _, p := range got.Params {
		if p.Key == "pitch" || p.Key == "volume" {
			defaults[p.Key] = p.Default
		}
	}
	if defaults["pitch"] != float64(1) || defaults["volume"] != float64(50) {
		t.Fatalf("重建后默认值 = %#v，want pitch=1 volume=50", defaults)
	}

	var cfg model.ModelCapabilityConfig
	if err := gdb.First(&cfg, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("重读 flash 配置失败: %v", err)
	}
	if cfg.Version != before.Version || cfg.UpdatedBy != before.UpdatedBy || !bytes.Equal(cfg.Rules, before.Rules) {
		t.Fatalf("重建契约不应改能力配置：version %d→%d updated_by %d→%d",
			before.Version, cfg.Version, before.UpdatedBy, cfg.UpdatedBy)
	}

	if err := ReconcileQwenAudioParamDefaults(gdb); err != nil {
		t.Fatalf("重复校正失败: %v", err)
	}
	var markers int64
	if err := gdb.Model(&model.DataMigration{}).Where("name = ?", qwenAudioParamDefaultsMarker).Count(&markers).Error; err != nil {
		t.Fatalf("查询校正标记失败: %v", err)
	}
	if markers != 1 {
		t.Fatalf("校正标记数 = %d, want 1", markers)
	}
}
