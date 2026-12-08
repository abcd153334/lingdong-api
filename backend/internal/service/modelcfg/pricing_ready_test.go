package modelcfg

import (
	"testing"

	_ "lingdong-api/internal/relay/adapters"

	"lingdong-api/internal/model"
)

func TestResolveBindingAdapterPreference(t *testing.T) {
	cases := []struct {
		name      string
		channel   string
		requested string
		modality  string
		want      string
		warn      bool
	}{
		{"grsai chat falls back", "grsai", "", "chat", "openai", false},
		{"grsai image keeps native", "grsai", "", "image", "grsai", false},
		{"explicit unsupported still accepted", "grsai", "grsai", "chat", "grsai", true},
		{"neither supports music warns", "grsai", "", "music", "grsai", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, warn, err := ResolveBindingAdapter(nil, c.channel, c.requested, c.modality)
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if got != c.want {
				t.Fatalf("adapter=%q want %q", got, c.want)
			}
			if (warn != "") != c.warn {
				t.Fatalf("warning=%q want warn=%v", warn, c.warn)
			}
		})
	}
}

func TestPricingReadyDistinguishesZeroFromMissing(t *testing.T) {
	zero := int64(0)
	if PricingReady(&model.Model{BillingMode: model.BillingModeTokens}) {
		t.Fatal("缺 input 价不应 ready")
	}
	if !PricingReady(&model.Model{BillingMode: model.BillingModeTokens, Prices: model.Prices{Input: &zero}}) {
		t.Fatal("0 价是合法免费，应该 ready")
	}
	if PricingReady(&model.Model{BillingMode: model.BillingModeSpec, Modality: "image",
		SpecPrices: model.SpecPrices{Kind: "per_image"}}) {
		t.Fatal("spec 缺档位不应 ready")
	}
}

func TestBuildAllowUnpricedOnlyForDisabledDraft(t *testing.T) {
	yes := true
	if _, err := Build(Input{ID: "draft", Vendor: "v", Modality: "chat",
		BillingMode: model.BillingModeTokens, BillingModeSet: true,
		Enabled: &yes, AllowUnpriced: true}); err == nil {
		t.Fatal("启用态草稿必须被拒绝")
	}
	no := false
	m, err := Build(Input{ID: "draft", Vendor: "v", Modality: "image",
		BillingMode: model.BillingModeSpec, BillingModeSet: true,
		Enabled: &no, AllowUnpriced: true})
	if err != nil {
		t.Fatalf("停用草稿应允许: %v", err)
	}
	if m.SpecPrices.Kind != "per_image" || m.Enabled {
		t.Fatalf("草稿形状不符: %+v", m)
	}
}
