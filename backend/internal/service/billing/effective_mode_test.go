package billing

import (
	"testing"

	"lingdong-api/internal/model"
)

func TestEffectiveModeForMediaOnly(t *testing.T) {
	sp := model.SpecPrices{Kind: "per_image", TierPrice: map[string]int64{"1K": 1_000_000}}
	if got := EffectiveModeFor(model.BillingModeTokens, sp, "image"); got != model.BillingModeSpec {
		t.Fatalf("image tokens+spec=%s, want spec", got)
	}
	if got := EffectiveModeFor(model.BillingModeTokens, sp, "chat"); got != model.BillingModeTokens {
		t.Fatalf("chat tokens+spec=%s, want tokens", got)
	}
	if got := EffectiveModeFor(model.BillingModeCall, sp, "image"); got != model.BillingModeCall {
		t.Fatalf("call must not downgrade: %s", got)
	}
	if got := EffectiveModeFor("", sp, "video"); got != model.BillingModeSpec {
		t.Fatalf("empty+spec media=%s, want spec", got)
	}
}
