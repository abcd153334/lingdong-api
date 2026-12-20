package relay

import (
	"testing"
	"time"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/stats"
)

func TestBuildProjectUsageStatsFoldsCloudAndBYOK(t *testing.T) {
	now := time.Now().In(stats.Location())
	rows := []projectUsageRow{
		{
			CreatedAt: now, Status: model.UsageStatusSettled, HTTPStatus: 200,
			Currency: "CNY", Charge: 1000, PromptTokens: 10, CompletionTokens: 5,
			Modality: "chat", Model: "m1",
		},
		{
			CreatedAt: now, Status: model.UsageStatusSettled, HTTPStatus: 200,
			Currency: "CNY", Charge: 0, Modality: "chat", Model: "custom", UsageSource: "byok",
		},
		{
			CreatedAt: now, Status: model.UsageStatusPending, HTTPStatus: 200,
			Currency: "CNY", Frozen: 500, Modality: "image", Model: "m2", ImageN: 2,
		},
		{
			CreatedAt: now, Status: model.UsageStatusReleased, HTTPStatus: 502,
			ErrorMsg: "上游失败", Modality: "video", Model: "m3", VideoSeconds: 5,
		},
	}
	view := buildProjectUsageStats("p1", "all", now, rows, false)

	if view.All.Calls != 4 || view.All.Cloud.Calls != 4 || view.All.Local.Calls != 0 {
		t.Fatalf("calls = all:%d cloud:%d local:%d, want 4/4/0",
			view.All.Calls, view.All.Cloud.Calls, view.All.Local.Calls)
	}
	if view.All.Cloud.SuccessCalls != 2 {
		t.Fatalf("successCalls = %d, want 2", view.All.Cloud.SuccessCalls)
	}
	if view.All.Cloud.PendingCalls != 1 || view.All.Cloud.FailedCalls != 1 {
		t.Fatalf("pending/failed = %d/%d, want 1/1",
			view.All.Cloud.PendingCalls, view.All.Cloud.FailedCalls)
	}
	if len(view.All.Cloud.ByCurrency) != 1 || view.All.Cloud.ByCurrency[0].Micros != 1000 {
		t.Fatalf("byCurrency = %+v, want 1000 CNY", view.All.Cloud.ByCurrency)
	}

	var custom *projectUsageModelRow
	for i := range view.ByModel {
		if view.ByModel[i].ModelID == "custom" {
			custom = &view.ByModel[i]
		}
	}
	if custom == nil || custom.VendorName != "自定义" || custom.CostKind != "none" {
		t.Fatalf("BYOK 行未按自定义/未计价聚合: %+v", custom)
	}

	var image, video *projectUsageCapabilityRow
	for i := range view.ByCapability {
		switch view.ByCapability[i].Type {
		case "image":
			image = &view.ByCapability[i]
		case "video":
			video = &view.ByCapability[i]
		}
	}
	if image == nil || image.Units["images"] != 2 {
		t.Fatalf("image units = %+v, want images=2", image)
	}
	if video == nil || video.Units["seconds"] != 5 {
		t.Fatalf("video units = %+v, want seconds=5", video)
	}
	if view.TrendDays != 30 {
		t.Fatalf("trendDays = %d, want 30", view.TrendDays)
	}
	if len(view.Trend) == 0 || view.Trend[len(view.Trend)-1].CloudCalls != 4 {
		t.Fatalf("trend 最后一天调用数 = %+v, want 4", view.Trend[len(view.Trend)-1])
	}
	if view.CloudHint == "" {
		t.Fatal("存在 BYOK 行时必须给出 cloudHint")
	}
}

func TestProjectUsageTypeMapping(t *testing.T) {
	cases := map[string]string{
		"chat": "llm", "image": "image", "video": "video",
		"audio": "tts", "music": "music", "embedding": "other", "": "other",
	}
	for modality, want := range cases {
		if got := projectUsageType(modality); got != want {
			t.Fatalf("projectUsageType(%q) = %q, want %q", modality, got, want)
		}
	}
}
