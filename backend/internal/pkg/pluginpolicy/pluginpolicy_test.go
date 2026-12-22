package pluginpolicy

import (
	"reflect"
	"testing"
)

func TestNormalizeWebInstallKindsMapsLegacyTeamToAgent(t *testing.T) {
	got := normalizeWebInstallKinds([]string{"node", "skill", "team", "tool", "agent", "unknown", " "})
	want := []string{"node", "skill", "agent", "tool"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("归一化结果错误：got=%v want=%v", got, want)
	}
}
