package db

import (
	"testing"
	"time"

	"lingdong-api/internal/model"
)

// TestMigrateDocsAudioQwenReplayV2 守 M77：只删 audio-qwen 节点下 origin=seed 的接口页，
// 人工页保留；重复执行幂等。
func TestMigrateDocsAudioQwenReplayV2(t *testing.T) {
	gdb := withIndexDB(t)
	now := time.Now()

	node := model.DocNode{
		Key: "audio-qwen", Kind: model.DocNodeFamily, Section: "audio",
		Title: "阿里千问", Summary: "摘要", Blocks: model.JSON(`[]`),
		Status: model.DocPublished, PublishedAt: &now, Version: 1, Origin: model.DocOriginSeed,
	}
	if err := gdb.Create(&node).Error; err != nil {
		t.Fatalf("建阿里千问节点失败: %v", err)
	}
	speechDocID := "audio/speech"
	seed := model.DocEndpoint{
		NodeID: node.ID, Key: "ep-audio-qwen-audio-speech",
		Name: "语音合成", Method: "POST", Path: "/v1/audio/speech",
		TransportDocID: &speechDocID, Origin: model.DocOriginSeed, Status: model.DocPublished,
	}
	manual := model.DocEndpoint{
		NodeID: node.ID, Key: "ep-audio-qwen-manual",
		Name: "人工页", Method: "POST", Path: "/v1/audio/speech",
		TransportDocID: &speechDocID, Origin: model.DocOriginManual, Status: model.DocPublished,
	}
	for _, ep := range []*model.DocEndpoint{&seed, &manual} {
		if err := gdb.Create(ep).Error; err != nil {
			t.Fatalf("建接口页 %s 失败: %v", ep.Key, err)
		}
	}

	applied, err := MigrateDocsAudioQwenReplayV2(gdb)
	if err != nil {
		t.Fatalf("重播失败: %v", err)
	}
	if !applied {
		t.Fatal("存在旧种子页时 applied 必须为 true")
	}
	var n int64
	if err := gdb.Model(&model.DocEndpoint{}).Where("key = ?", seed.Key).Count(&n).Error; err != nil {
		t.Fatalf("查询种子页失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("种子页应被删除，实际 %d 条", n)
	}
	if err := gdb.Model(&model.DocEndpoint{}).Where("key = ?", manual.Key).Count(&n).Error; err != nil {
		t.Fatalf("查询人工页失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("人工页应保留，实际 %d 条", n)
	}
	if applied2, err := MigrateDocsAudioQwenReplayV2(gdb); err != nil {
		t.Fatalf("重复执行应幂等: %v", err)
	} else if applied2 {
		t.Fatal("已执行过时 applied 必须为 false")
	}
}
