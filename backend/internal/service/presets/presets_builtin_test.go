package presets

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/modelcap"
)

// 本文件守「出厂种子本身」的三条底线。它不连库 —— 数据脏了不该等到写库才炸。
//
//  1. **每个内置渠道都必须有可跳转的官网**：新用户第一眼看到的就是渠道名 + 官网入口，
//     留空等于给了一条"没有出处"的渠道（运营也无法判断这是哪一家）。
//  2. **种子里绝不能出现凭据或租户私有对象**：种子会进公开仓 + 进每个新实例，
//     一次误导出就是全网都知道的密钥（或别人账号里的工作流 ID）。
//  3. **组标识唯一、版本合法**：marker 撞车会让后一组永远不写入（且不报错）。

// mustHaveWebsite 断言每个内置组都配了合法官网（这是产品决策，不是建议）。
func TestBuiltinGroupsAllHaveWebsite(t *testing.T) {
	groups := builtinPresetGroups()
	if len(groups) == 0 {
		t.Fatal("presets_builtin.json 为空：出厂骨架没了，新实例将没有任何参考配置")
	}
	for _, g := range groups {
		w := strings.TrimSpace(g.Channel.Website)
		if w == "" {
			t.Errorf("%s 的渠道 %q 没有配置官网：内置渠道必须显式给出上游官网", g.MarkerKey, g.Channel.Name)
			continue
		}
		u, err := url.Parse(w)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			t.Errorf("%s 的官网不是合法 http(s) 地址：%q", g.MarkerKey, w)
		}
	}
}

// 现网导出的组必须都在：少一组 = 少一整套渠道与模型，而启动不会报错。
func TestBuiltinGroupsCoverProductionSet(t *testing.T) {
	want := []string{
		"builtin_presets.duomiapi",
		"builtin_presets.metaso",
		"builtin_presets.metaso-2",
		"builtin_presets.autodl",
		"builtin_presets.deepseek",
	}
	have := map[string]bool{}
	for _, g := range builtinPresetGroups() {
		have[g.MarkerKey] = true
	}
	for _, k := range want {
		if !have[k] {
			t.Errorf("内置预设缺组 %s（现网在用的配置不能从出厂骨架里消失）", k)
		}
	}
}

// 种子必须干净：无凭据、无租户私有对象、无上传图标。
func TestBuiltinSeedHasNoSecrets(t *testing.T) {
	raw := string(builtinPresetJSON)

	// 三类凭据形态：OpenAI 风格、AWS、PEM 私钥。
	secretPatterns := map[string]*regexp.Regexp{
		"sk- 密钥": regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{8,}`),
		"AWS AK": regexp.MustCompile(`\bAKIA[0-9A-Z]{12,}`),
		"PEM 私钥": regexp.MustCompile(`BEGIN [A-Z ]*PRIVATE KEY`),
		"上传图标对象": regexp.MustCompile(`"upload:`),
	}
	for name, re := range secretPatterns {
		if loc := re.FindString(raw); loc != "" {
			t.Errorf("种子正文出现%s：%s（凭据与租户对象绝不能进出厂数据）", name, loc)
		}
	}

	// keys / key_meta / balance 是运行期状态，不是出厂事实：出现即说明导出工具漏了清洗。
	for _, banned := range []string{`"keys":`, `"key_meta":`, `"balance_cny":`, `"health":`} {
		if strings.Contains(raw, banned) {
			t.Errorf("种子正文出现运行期字段 %s：请用 tools/presetdump 重新导出", banned)
		}
	}
}

func TestBuiltinMusicPresetRoles(t *testing.T) {
	for _, g := range builtinPresetGroups() {
		for _, m := range g.Models {
			switch m.ID {
			case "chirp-hawk":
				if !apidoc.HasCap(m.Caps, apidoc.CapMusic) || apidoc.HasCap(m.Caps, apidoc.CapLyrics) {
					t.Fatalf("chirp-hawk 必须只声明作曲: %v", m.Caps)
				}
			case "suno-lyrics":
				if apidoc.HasCap(m.Caps, apidoc.CapMusic) || !apidoc.HasCap(m.Caps, apidoc.CapLyrics) {
					t.Fatalf("suno-lyrics 必须只声明写词: %v", m.Caps)
				}
				if m.DisplayName != "SUNO 写词" {
					t.Fatalf("suno-lyrics 展示名应为 SUNO 写词，实际 %q", m.DisplayName)
				}
			}
		}
	}
}

// 组标识唯一 + 版本合法：marker 撞车会让后一组静默不写入。
func TestBuiltinGroupKeysUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, g := range presetGroups() {
		if seen[g.MarkerKey] {
			t.Errorf("marker 重复：%s（后一组将永远不写入）", g.MarkerKey)
		}
		seen[g.MarkerKey] = true
		if g.Version < 1 {
			t.Errorf("%s 的 version 必须 ≥ 1（0 与「未写入」不可区分）", g.MarkerKey)
		}
		if !strings.HasPrefix(g.RowGroup(), "builtin.") {
			t.Errorf("%s 的行标记不是 builtin.*：%q", g.MarkerKey, g.RowGroup())
		}
	}
}

// TestBuiltinMetasoH3RefAudioConstraints 秘塔两个 H3 通道必须声明同一套参考音频时长约束（含 fast 通道的条数）。
func TestBuiltinMetasoH3RefAudioConstraints(t *testing.T) {
	want := map[string]bool{"minimax-h3": false, "minimax-h3-fast": false}
	for _, g := range builtinPresetGroups() {
		if g.MarkerKey != "builtin_presets.metaso" && g.MarkerKey != "builtin_presets.metaso-2" {
			continue
		}
		for _, m := range g.Models {
			if _, ok := want[m.ID]; !ok || m.Capability == nil {
				continue
			}
			c := m.Capability
			if c.RefAudiosMax != 3 || c.RefAudiosMinSeconds == nil || *c.RefAudiosMinSeconds != 2 ||
				c.RefAudiosMaxSeconds == nil || *c.RefAudiosMaxSeconds != 15 ||
				c.RefAudiosMaxTotalSeconds == nil || *c.RefAudiosMaxTotalSeconds != 15 {
				t.Errorf("%s/%s 参考音频约束错误：%+v", g.MarkerKey, m.ID, c)
			}
			want[m.ID] = true
		}
	}
	for id, found := range want {
		if !found {
			t.Errorf("未在秘塔预设中找到带约束的 %s", id)
		}
	}
}

// TestMergePresetCapabilityBackfillsRefAudioDurations 存量 {max:3} 规则必须按字段补齐时长，且不覆盖已有非空值。
func TestMergePresetCapabilityBackfillsRefAudioDurations(t *testing.T) {
	minSec, maxSec, totalSec := 2.0, 15.0, 15.0
	cap := &presetCapability{
		RefAudiosMax:             3,
		RefAudiosMinSeconds:      &minSec,
		RefAudiosMaxSeconds:      &maxSec,
		RefAudiosMaxTotalSeconds: &totalSec,
	}
	rules := &modelcap.Rules{Kind: "video", ReferenceAudios: &modelcap.RefCount{Max: 3}}
	mergePresetCapability(rules, cap)
	if rules.ReferenceAudios == nil || rules.ReferenceAudios.MinSeconds == nil || *rules.ReferenceAudios.MinSeconds != 2 ||
		rules.ReferenceAudios.MaxSeconds == nil || *rules.ReferenceAudios.MaxSeconds != 15 ||
		rules.ReferenceAudios.MaxTotalSeconds == nil || *rules.ReferenceAudios.MaxTotalSeconds != 15 {
		t.Fatalf("存量规则未补齐时长：%+v", rules.ReferenceAudios)
	}

	existingMax := 30.0
	rules2 := &modelcap.Rules{Kind: "video", ReferenceAudios: &modelcap.RefCount{Max: 3, MaxSeconds: &existingMax}}
	mergePresetCapability(rules2, cap)
	if rules2.ReferenceAudios.MaxSeconds == nil || *rules2.ReferenceAudios.MaxSeconds != 30 {
		t.Fatalf("已有非空值不应被覆盖：%+v", rules2.ReferenceAudios)
	}
}
