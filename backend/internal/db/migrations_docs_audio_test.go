package db

import (
	"testing"
	"time"

	"lingdong-api/internal/model"
)

// TestMigrateDocsAudioReplay 守 M73：
//  1. 只删通用语音两族下 origin=seed 的接口页（含上一轮误挂的音色页），人工页保留；
//  2. 通用族节点标题/摘要同步为「通用语音合成/通用语音识别」；
//  3. 原本发布过、被删空转草稿的种子节点恢复发布态；从未发布的节点不擅自发布；
//  4. 重复执行幂等。
func TestMigrateDocsAudioReplay(t *testing.T) {
	gdb := withIndexDB(t)
	now := time.Now()

	ttsNode := model.DocNode{
		Key: "audio-indextts", Kind: model.DocNodeFamily, Section: "audio",
		Title: "语音合成", Summary: "旧摘要", Blocks: model.JSON(`[]`),
		Status: model.DocDraft, PublishedAt: &now, Version: 1, Origin: model.DocOriginSeed,
	}
	if err := gdb.Create(&ttsNode).Error; err != nil {
		t.Fatalf("建通用语音合成节点失败: %v", err)
	}
	asrNode := model.DocNode{
		Key: "audio-whisper", Kind: model.DocNodeFamily, Section: "audio",
		Title: "语音识别", Summary: "旧摘要", Blocks: model.JSON(`[]`),
		Status: model.DocDraft, PublishedAt: nil, Version: 1, Origin: model.DocOriginSeed,
	}
	if err := gdb.Create(&asrNode).Error; err != nil {
		t.Fatalf("建通用语音识别节点失败: %v", err)
	}

	speechDocID := "audio/speech"
	voiceDocID := "audio/voices/design"
	asrDocID := "audio/transcriptions"
	manualDocID := "audio/speech"

	seedSpeech := model.DocEndpoint{
		NodeID: ttsNode.ID, Key: "ep-audio-indextts-audio-speech",
		Name: "语音合成", Method: "POST", Path: "/v1/audio/speech",
		TransportDocID: &speechDocID, Origin: model.DocOriginSeed, Status: model.DocPublished,
	}
	seedVoice := model.DocEndpoint{
		NodeID: ttsNode.ID, Key: "ep-audio-indextts-audio-voices-design",
		Name: "音色设计", Method: "POST", Path: "/v1/audio/voices/design",
		TransportDocID: &voiceDocID, Origin: model.DocOriginSeed, Status: model.DocPublished,
	}
	manual := model.DocEndpoint{
		NodeID: ttsNode.ID, Key: "ep-audio-indextts-manual",
		Name: "人工页", Method: "POST", Path: "/v1/audio/speech",
		TransportDocID: &manualDocID, Origin: model.DocOriginManual, Status: model.DocPublished,
	}
	seedASR := model.DocEndpoint{
		NodeID: asrNode.ID, Key: "ep-audio-whisper-audio-transcriptions",
		Name: "语音转写", Method: "POST", Path: "/v1/audio/transcriptions",
		TransportDocID: &asrDocID, Origin: model.DocOriginSeed, Status: model.DocPublished,
	}
	for _, ep := range []*model.DocEndpoint{&seedSpeech, &seedVoice, &manual, &seedASR} {
		if err := gdb.Create(ep).Error; err != nil {
			t.Fatalf("建接口页 %s 失败: %v", ep.Key, err)
		}
	}
	// 子行：种子页字段应被删，人工页字段应保留。
	seedField := model.DocEndpointField{
		EndpointID: seedSpeech.ID, Name: "input", Type: "string", Required: "required",
		In: "body", Tier: "platform",
	}
	manualField := model.DocEndpointField{
		EndpointID: manual.ID, Name: "input", Type: "string", Required: "required",
		In: "body", Tier: "platform",
	}
	for _, f := range []*model.DocEndpointField{&seedField, &manualField} {
		if err := gdb.Create(f).Error; err != nil {
			t.Fatalf("建字段失败: %v", err)
		}
	}

	applied, err := MigrateDocsAudioReplay(gdb)
	if err != nil {
		t.Fatalf("重播失败: %v", err)
	}
	if !applied {
		t.Fatal("存在旧种子页时 applied 必须为 true")
	}

	// 种子页（含误挂音色页）被删，人工页保留。
	for _, key := range []string{seedSpeech.Key, seedVoice.Key, seedASR.Key} {
		var n int64
		if err := gdb.Model(&model.DocEndpoint{}).Where("key = ?", key).Count(&n).Error; err != nil {
			t.Fatalf("查询 %s 失败: %v", key, err)
		}
		if n != 0 {
			t.Fatalf("种子页 %s 应被删除", key)
		}
	}
	var manualCount int64
	if err := gdb.Model(&model.DocEndpoint{}).Where("key = ?", manual.Key).Count(&manualCount).Error; err != nil {
		t.Fatalf("查询人工页失败: %v", err)
	}
	if manualCount != 1 {
		t.Fatalf("人工页应保留，实际 %d 条", manualCount)
	}
	var seedFieldCount int64
	if err := gdb.Model(&model.DocEndpointField{}).Where("endpoint_id = ?", seedSpeech.ID).Count(&seedFieldCount).Error; err != nil {
		t.Fatalf("查询种子字段失败: %v", err)
	}
	if seedFieldCount != 0 {
		t.Fatalf("种子页字段应随接口页删除，实际 %d 条", seedFieldCount)
	}
	var manualFieldCount int64
	if err := gdb.Model(&model.DocEndpointField{}).Where("endpoint_id = ?", manual.ID).Count(&manualFieldCount).Error; err != nil {
		t.Fatalf("查询人工字段失败: %v", err)
	}
	if manualFieldCount != 1 {
		t.Fatalf("人工页字段应保留，实际 %d 条", manualFieldCount)
	}

	// 节点标题/摘要更新；原本发布过的节点恢复发布态，未发布的保持草稿。
	var gotTTS, gotASR model.DocNode
	if err := gdb.First(&gotTTS, ttsNode.ID).Error; err != nil {
		t.Fatalf("读通用语音合成节点失败: %v", err)
	}
	if gotTTS.Title != "通用语音合成" || gotTTS.Status != model.DocPublished || gotTTS.PublishedAt == nil {
		t.Fatalf("通用语音合成节点应更新标题并恢复发布: %+v", gotTTS)
	}
	if err := gdb.First(&gotASR, asrNode.ID).Error; err != nil {
		t.Fatalf("读通用语音识别节点失败: %v", err)
	}
	if gotASR.Title != "通用语音识别" || gotASR.Status != model.DocDraft || gotASR.PublishedAt != nil {
		t.Fatalf("未发布过的通用语音识别节点应只改标题、不擅自发布: %+v", gotASR)
	}

	// 幂等：第二次执行不报错且 applied=false。
	if applied2, err := MigrateDocsAudioReplay(gdb); err != nil {
		t.Fatalf("重复执行应幂等: %v", err)
	} else if applied2 {
		t.Fatal("已执行过时 applied 必须为 false")
	}
}
