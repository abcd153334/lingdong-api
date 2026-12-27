package db

import (
	"testing"
	"time"

	"lingdong-api/internal/model"
)

// TestMigrateDocsAudioQwenReplay 守 M74：
//  1. 只删 audio-qwen 节点下 origin=seed 的接口页，人工页保留；
//  2. 节点标题/摘要同步；原本发布过、被删空转草稿的种子节点恢复发布态；未发布过的不擅自发布；
//  3. 重复执行幂等。
func TestMigrateDocsAudioQwenReplay(t *testing.T) {
	gdb := withIndexDB(t)
	now := time.Now()

	node := model.DocNode{
		Key: "audio-qwen", Kind: model.DocNodeFamily, Section: "audio",
		Title: "旧标题", Summary: "旧摘要", Blocks: model.JSON(`[]`),
		Status: model.DocDraft, PublishedAt: &now, Version: 1, Origin: model.DocOriginSeed,
	}
	if err := gdb.Create(&node).Error; err != nil {
		t.Fatalf("建阿里千问节点失败: %v", err)
	}

	speechDocID := "audio/speech"
	manualDocID := "audio/speech"
	seed := model.DocEndpoint{
		NodeID: node.ID, Key: "ep-audio-qwen-audio-speech",
		Name: "语音合成", Method: "POST", Path: "/v1/audio/speech",
		TransportDocID: &speechDocID, Origin: model.DocOriginSeed, Status: model.DocPublished,
	}
	manual := model.DocEndpoint{
		NodeID: node.ID, Key: "ep-audio-qwen-manual",
		Name: "人工页", Method: "POST", Path: "/v1/audio/speech",
		TransportDocID: &manualDocID, Origin: model.DocOriginManual, Status: model.DocPublished,
	}
	for _, ep := range []*model.DocEndpoint{&seed, &manual} {
		if err := gdb.Create(ep).Error; err != nil {
			t.Fatalf("建接口页 %s 失败: %v", ep.Key, err)
		}
	}
	seedField := model.DocEndpointField{
		EndpointID: seed.ID, Name: "voice", Type: "string", Required: "optional",
		In: "body", Tier: "platform",
	}
	manualField := model.DocEndpointField{
		EndpointID: manual.ID, Name: "voice", Type: "string", Required: "optional",
		In: "body", Tier: "platform",
	}
	for _, f := range []*model.DocEndpointField{&seedField, &manualField} {
		if err := gdb.Create(f).Error; err != nil {
			t.Fatalf("建字段失败: %v", err)
		}
	}

	applied, err := MigrateDocsAudioQwenReplay(gdb)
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
	if err := gdb.Model(&model.DocEndpointField{}).Where("endpoint_id = ?", seed.ID).Count(&n).Error; err != nil {
		t.Fatalf("查询种子字段失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("种子页字段应随接口页删除，实际 %d 条", n)
	}
	if err := gdb.Model(&model.DocEndpointField{}).Where("endpoint_id = ?", manual.ID).Count(&n).Error; err != nil {
		t.Fatalf("查询人工字段失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("人工页字段应保留，实际 %d 条", n)
	}

	var got model.DocNode
	if err := gdb.First(&got, node.ID).Error; err != nil {
		t.Fatalf("读节点失败: %v", err)
	}
	if got.Title != "阿里千问" || got.Status != model.DocPublished || got.PublishedAt == nil {
		t.Fatalf("节点应更新标题并恢复发布: %+v", got)
	}

	if applied2, err := MigrateDocsAudioQwenReplay(gdb); err != nil {
		t.Fatalf("重复执行应幂等: %v", err)
	} else if applied2 {
		t.Fatal("已执行过时 applied 必须为 false")
	}
}
