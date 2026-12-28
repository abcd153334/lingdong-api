package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"lingdong-api/internal/relay"
	_ "lingdong-api/internal/relay/adapters"
	relayspec "lingdong-api/internal/relay/spec"
	"lingdong-api/internal/service/billing"
)

// 本文件是知识包与真实代码的一致性门禁。
//
// 背景：运行时代码多次升级（model_contracts、4k 视频档、Grsai 异步图片、
// 端点严格校验、upstream_model 可空），但 skill/*.md 与 testdata/examples 是
// 静态资产，改代码不会自动改文档。这里用低成本的纯文件/纯函数测试把最容易
// 漂移的事实绑定到代码常量上，避免 AI 继续输出“看起来对、validate_draft 必拒”
// 的提案。

// skillBody 取一篇知识包的正文；缺失直接失败，避免拼错 id 让门禁静默空转。
func skillBody(t *testing.T, id string) string {
	t.Helper()
	for _, d := range skillDocs {
		if d.ID == id {
			return d.Body
		}
	}
	t.Fatalf("知识包缺少 %s（可选：%s）", id, strings.Join(SkillIDs(), "、"))
	return ""
}

// TestExamplesPassPlanStructure 是示例的默认 CI 门禁。
//
// 不依赖 LD_TEST_DSN：只走 DecodePlan + ValidateStructure，确保示例不会包含
// 已被删除的模型字段（endpoints/capabilities）或其它结构错误。
// 完整的 validate_draft（含 DB 预演）仍由 TestExamplesPassValidateDraft 覆盖。
func TestExamplesPassPlanStructure(t *testing.T) {
	names := ExampleNames()
	if len(names) == 0 {
		t.Fatal("没有任何示例资产")
	}
	for _, name := range names {
		raw, err := Example(name)
		if err != nil {
			t.Fatalf("读取示例 %s 失败: %v", name, err)
		}
		// 示例是 validate_draft 的入参：只有 operations，没有 summary。
		// validate_draft 内部会补一个 summary 再走 DecodePlan + ValidateStructure
		// （见 toolValidateDraft），这里复刻同一条纯结构路径，避免依赖 DB。
		var probe struct {
			Operations json.RawMessage `json:"operations"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			t.Fatalf("示例 %s 不是合法 JSON: %v", name, err)
		}
		planRaw, err := json.Marshal(map[string]any{
			"summary":    "草稿预演",
			"operations": probe.Operations,
		})
		if err != nil {
			t.Fatalf("示例 %s 组装预演参数失败: %v", name, err)
		}
		plan, err := DecodePlan(planRaw)
		if err != nil {
			t.Fatalf("示例 %s 严格解码失败（模型照抄就会被拒）: %v", name, err)
		}
		if err := plan.ValidateStructure(ProposalKindChange); err != nil {
			t.Fatalf("示例 %s 结构校验失败（模型照抄就会被拒）: %v", name, err)
		}
	}
}

// TestSkillPricingMatchesBillingTiers 把“视频档位”这类会变的事实绑到 billing 常量。
func TestSkillPricingMatchesBillingTiers(t *testing.T) {
	body := skillBody(t, "40-pricing")
	has4K := false
	for _, tier := range billing.VideoTierKeys {
		if tier == "4k" {
			has4K = true
			break
		}
	}
	if has4K {
		if strings.Contains(body, "没有 4k") {
			t.Fatal("40-pricing 仍写“视频档位没有 4k”，但 billing.VideoTierKeys 已含 4k")
		}
		if !strings.Contains(body, "4k") {
			t.Fatal("40-pricing 未提及 4k，但 billing.VideoTierKeys 已含 4k")
		}
	} else if !strings.Contains(body, "没有 4k") {
		t.Fatal("billing.VideoTierKeys 不含 4k，但 40-pricing 未说明该限制")
	}
}

// TestSkillAsyncImageMatrixMentionsGrsai 防止异步图片承接方再次漏写。
func TestSkillAsyncImageMatrixMentionsGrsai(t *testing.T) {
	var imagesAsync bool
	for _, ep := range relay.AsyncEndpointsOf("grsai") {
		if ep == "images/generations" {
			imagesAsync = true
			break
		}
	}
	if !imagesAsync {
		t.Fatal("grsai 适配器未声明 images/generations 异步；若已下线请同步修改本门禁与知识包")
	}
	body := skillBody(t, "24-async-task")
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "| `images/generations`") {
			if !strings.Contains(line, "Grsai") {
				t.Fatalf("24-async-task 的 images/generations 行漏了 Grsai: %s", line)
			}
			return
		}
	}
	t.Fatal("24-async-task 找不到 images/generations 表格行")
}

// TestSkillSpecDSLLimitsMatchCode 把规格限额绑到 relay/spec 常量。
func TestSkillSpecDSLLimitsMatchCode(t *testing.T) {
	body := skillBody(t, "30-spec-dsl")
	checks := []string{
		fmt.Sprintf("端点 ≤%d", relayspec.MaxEndpoints),
		fmt.Sprintf("常量键 ≤%d", relayspec.MaxConstKeys),
		fmt.Sprintf("数组映射 ≤%d 项", relayspec.MaxArrays),
		fmt.Sprintf("扩展字段 ≤%d", relayspec.MaxRequestFields),
		fmt.Sprintf("路径占位符 ≤%d", relayspec.MaxPathVars),
		fmt.Sprintf("路径 ≤%d 字节", relayspec.MaxPathLen),
		fmt.Sprintf("整份 ≤%dKB", relayspec.MaxSpecBytes/1024),
	}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Fatalf("30-spec-dsl 缺少限额 %q（来自 relay/spec 常量）", want)
		}
	}
}

// TestSkillTtsReferenceAudioFacts 守 TTS 参考音频的知识包与示例不漂移。
//
// 背景：/v1/audio/speech 已支持 JSON/multipart 与 reference_audio，但知识包是静态资产；
// 如果只改运行时代码，助手仍会按旧认知把参考音频当 voice，或不知道平台支持 multipart。
func TestSkillBridgeBudgetAndEndpointFacts(t *testing.T) {
	var all strings.Builder
	for _, d := range skillDocs {
		out, _, _, ok := ReadSkill(d.ID, 0, 1<<20)
		if !ok {
			t.Fatalf("知识包 %s 读不出来", d.ID)
		}
		all.WriteString(out)
		all.WriteString("\n")
	}
	text := all.String()
	for _, kw := range []string{"timeout_secs", "等待预算", "调用端/", "spec_supported"} {
		if !strings.Contains(text, kw) {
			t.Fatalf("知识包缺少 bridge/端点约束关键词 %q", kw)
		}
	}
	if strings.Contains(skillBody(t, "24-async-task"), "audio/lyrics | music | 多米、规格声明") {
		t.Fatal("24-async-task 仍把规格不支持的 audio/lyrics 教成规格声明")
	}
	if strings.Contains(skillBody(t, "32-spec-bridge"), "timeout_secs:120") {
		t.Fatal("32-spec-bridge 不应把长任务示例改成默认 120（示例保留 600 并说明按 SLA）")
	}
}

func TestSkillTtsReferenceAudioFacts(t *testing.T) {
	var all strings.Builder
	for _, d := range skillDocs {
		out, _, _, ok := ReadSkill(d.ID, 0, 1<<20)
		if !ok {
			t.Fatalf("知识包 %s 读不出来", d.ID)
		}
		all.WriteString(out)
		all.WriteString("\n")
	}
	for _, kw := range []string{"reference_audio", "audio/speech", "multipart", "4096"} {
		if !strings.Contains(all.String(), kw) {
			t.Fatalf("所有知识包都没提到 %q：助手不知道 TTS 参考音频的新能力", kw)
		}
	}
	raw, err := Example("bridge-tts")
	if err != nil {
		t.Fatalf("读取 TTS 示例失败: %v", err)
	}
	if !strings.Contains(string(raw), `"reference_audio"`) {
		t.Fatal("bridge-tts 示例缺少 reference_audio：助手没有可照抄的正例")
	}
	if !strings.Contains(string(raw), `"$req.reference_audio"`) {
		t.Fatal("bridge-tts 示例没有把 reference_audio 映射到上游字段")
	}
}

// TestSkillMentionsNoRemovedModelFields 防止知识包再次教写已删除的模型字段。
//
// 20-plan-shape 允许出现 `data.endpoints`，但只能出现在“不写”的说明行；
// 出现其它教学写法即失败。50-bindings 不应再出现该字段。
func TestSkillMentionsNoRemovedModelFields(t *testing.T) {
	for _, line := range strings.Split(skillBody(t, "20-plan-shape"), "\n") {
		if strings.Contains(line, "data.endpoints") && !strings.Contains(line, "不写") {
			t.Fatalf("20-plan-shape 仍在教写 data.endpoints: %s", line)
		}
	}
	bindings := skillBody(t, "50-bindings")
	for _, line := range strings.Split(bindings, "\n") {
		if strings.Contains(line, "data.endpoints") && !strings.Contains(line, "不写") && !strings.Contains(line, "不要写") {
			t.Fatalf("50-bindings 仍在教写 data.endpoints: %s", line)
		}
	}
	if strings.Contains(bindings, "模型声明的每个端点") {
		t.Fatal("50-bindings 仍在用“模型声明的端点”引导写 endpoints")
	}
}
