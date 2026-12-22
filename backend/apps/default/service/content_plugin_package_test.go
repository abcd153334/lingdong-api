package service

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func zipPackage(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, content := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("创建 zip 条目失败：%v", err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatalf("写入 zip 条目失败：%v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("关闭 zip 失败：%v", err)
	}
	return buf.Bytes()
}

func unzipEntry(t *testing.T, body []byte, name string) string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("读取 zip 失败：%v", err)
	}
	for _, file := range reader.File {
		if file.Name != name {
			continue
		}
		rc, err := file.Open()
		if err != nil {
			t.Fatalf("打开条目失败：%v", err)
		}
		defer rc.Close()
		var out bytes.Buffer
		if _, err := out.ReadFrom(rc); err != nil {
			t.Fatalf("读取条目失败：%v", err)
		}
		return out.String()
	}
	t.Fatalf("缺少条目 %s", name)
	return ""
}

func TestMaterializePackageVersionSkill(t *testing.T) {
	body := zipPackage(t, map[string]string{
		"pkg/SKILL.md":        "---\nname: demo\nversion: \"1.0.0\"\ndescription: 说明\n---\n\n# 正文\n保持不变\n",
		"pkg/references/a.md": "ref",
	})
	detected, err := DetectPackage(body)
	if err != nil {
		t.Fatalf("检测失败：%v", err)
	}
	out, err := materializePackageVersion(body, "1.0.2", detected)
	if err != nil {
		t.Fatalf("写入版本失败：%v", err)
	}
	confirmed, err := DetectPackage(out)
	if err != nil {
		t.Fatalf("改写后检测失败：%v", err)
	}
	if confirmed.Version != "1.0.2" || confirmed.Kind != "skill" || confirmed.Slug != "demo" {
		t.Fatalf("改写结果异常：%+v", confirmed)
	}
	skill := unzipEntry(t, out, "pkg/SKILL.md")
	if !strings.Contains(skill, `version: "1.0.2"`) {
		t.Fatalf("版本未写入：%s", skill)
	}
	if !strings.Contains(skill, "# 正文\n保持不变") {
		t.Fatalf("正文被改动：%s", skill)
	}
	if got := unzipEntry(t, out, "pkg/references/a.md"); got != "ref" {
		t.Fatalf("其它条目被改动：%q", got)
	}
}

func TestMaterializePackageVersionJSON(t *testing.T) {
	nodeBody := zipPackage(t, map[string]string{
		"plugin.json": `{"schema":1,"id":"demo-node","kind":"node","name":"demoNode","displayName":"演示","version":"1.0.0","contributes":{"node":{"name":"demoNode","entry":"demo.umd.js"}}}`,
		"demo.umd.js": "// demo",
	})
	detected, err := DetectPackage(nodeBody)
	if err != nil {
		t.Fatalf("检测失败：%v", err)
	}
	out, err := materializePackageVersion(nodeBody, "2.0.0", detected)
	if err != nil {
		t.Fatalf("写入版本失败：%v", err)
	}
	confirmed, err := DetectPackage(out)
	if err != nil || confirmed.Version != "2.0.0" || confirmed.Kind != "node" {
		t.Fatalf("改写结果异常：%+v err=%v", confirmed, err)
	}

	agentBody := zipPackage(t, map[string]string{
		"AGENT.md": "---\nname: crew\ndescription: 负责拆镜头\nmetadata:\n  displayName: 分镜组\n  version: 1.0.0\nskills:\n  - video-workflow\n---\n\n# 职责\n",
	})
	agentDetected, err := DetectPackage(agentBody)
	if err != nil {
		t.Fatalf("智能体检测失败：%v", err)
	}
	agentOut, err := materializePackageVersion(agentBody, "1.1.0", agentDetected)
	if err != nil {
		t.Fatalf("智能体写入版本失败：%v", err)
	}
	agentConfirmed, err := DetectPackage(agentOut)
	if err != nil || agentConfirmed.Version != "1.1.0" || agentConfirmed.Kind != "agent" {
		t.Fatalf("智能体改写结果异常：%+v err=%v", agentConfirmed, err)
	}
	if body := unzipEntry(t, agentOut, "AGENT.md"); !strings.Contains(body, "# 职责") {
		t.Fatalf("智能体正文被改动：%s", body)
	}
}

func TestRewriteAgentVersionSupportsFlowAndAnyIndent(t *testing.T) {
	cases := []string{
		"---\nname: crew\ndescription: 负责拆镜头\nmetadata: { displayName: 分镜组, version: 1.0.0 }\n---\n\n# 职责\n",
		"---\nname: crew\ndescription: 负责拆镜头\nmetadata:\n    displayName: 分镜组\n    version: 1.0.0\n---\n\n# 职责\n",
	}
	for index, source := range cases {
		out, err := rewriteAgentVersion([]byte(source), "2.0.0")
		if err != nil {
			t.Fatalf("case %d 写入版本失败：%v", index, err)
		}
		doc, err := parseAgentPackage(out)
		if err != nil {
			t.Fatalf("case %d 解析失败：%v", index, err)
		}
		if strings.TrimSpace(doc.Metadata.Version) != "2.0.0" {
			t.Fatalf("case %d 版本未写回：%q", index, doc.Metadata.Version)
		}
		if !strings.Contains(doc.Instructions, "# 职责") {
			t.Fatalf("case %d 正文被改动：%q", index, doc.Instructions)
		}
	}
}

func TestMaterializePackageVersionNoopAndInvalid(t *testing.T) {
	body := zipPackage(t, map[string]string{
		"SKILL.md": "---\nname: demo\nversion: \"1.0.0\"\ndescription: 说明\n---\n",
	})
	detected, err := DetectPackage(body)
	if err != nil {
		t.Fatalf("检测失败：%v", err)
	}
	same, err := materializePackageVersion(body, "1.0.0", detected)
	if err != nil {
		t.Fatalf("同版本应直接返回：%v", err)
	}
	if !bytes.Equal(same, body) {
		t.Fatalf("同版本不应改写包体")
	}

	noVersion := zipPackage(t, map[string]string{
		"SKILL.md": "---\nname: demo\ndescription: 说明\n---\n",
	})
	if _, err := materializePackageVersion(noVersion, "1.0.2", detected); err == nil {
		t.Fatalf("缺少 version 应返回错误")
	}
}

func TestRewriteSkillVersionMetadataBlock(t *testing.T) {
	source := []byte("---\nname: demo\ndescription: 说明\nmetadata:\n  displayName: 演示\n  version: 1.0.0\n---\n\n# 正文\n")
	out, err := rewriteSkillVersion(source, "2.1.0")
	if err != nil {
		t.Fatalf("metadata.version 改写失败：%v", err)
	}
	text := string(out)
	if !strings.Contains(text, `  version: "2.1.0"`) || strings.Count(text, "version:") != 1 {
		t.Fatalf("改写结果异常：%s", text)
	}
	if !strings.Contains(text, "# 正文") {
		t.Fatalf("正文被改动：%s", text)
	}
	detected, err := DetectPackage(zipPackage(t, map[string]string{"SKILL.md": text}))
	if err != nil || detected.Version != "2.1.0" {
		t.Fatalf("改写后版本不一致：%+v err=%v", detected, err)
	}
}

func TestRewriteSkillVersionTopLevelWins(t *testing.T) {
	source := []byte("---\nname: demo\ndisplay_name: 演示\ndescription: 说明\nversion: 1.0.0\nmetadata:\n  version: 0.1.0\n---\n\n# 正文\n")
	out, err := rewriteSkillVersion(source, "2.1.0")
	if err != nil {
		t.Fatalf("顶层 version 改写失败：%v", err)
	}
	detected, err := DetectPackage(zipPackage(t, map[string]string{"SKILL.md": string(out)}))
	if err != nil || detected.Version != "2.1.0" {
		t.Fatalf("顶层 version 应优先并改写为 2.1.0：%+v err=%v", detected, err)
	}
	if !strings.Contains(string(out), `version: "2.1.0"`) {
		t.Fatalf("顶层 version 未写回：%s", out)
	}
}

func TestRewriteSkillVersionFlowMetadata(t *testing.T) {
	source := []byte("---\nname: demo\ndescription: 说明\nmetadata: { displayName: 演示, version: 1.0.0 }\n---\n")
	out, err := rewriteSkillVersion(source, "3.0.0")
	if err != nil {
		t.Fatalf("flow metadata 改写失败：%v", err)
	}
	detected, err := DetectPackage(zipPackage(t, map[string]string{"SKILL.md": string(out)}))
	if err != nil || detected.Version != "3.0.0" {
		t.Fatalf("flow metadata 改写后版本不一致：%+v err=%v", detected, err)
	}
}
