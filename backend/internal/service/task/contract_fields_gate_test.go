package task

import (
	"testing"

	"lingdong-api/internal/modelfield"
)

// TestVideoContractRefFieldsHaveRuntimeHome 是「契约参考字段 ↔ 运行时」的回归门禁。
//
// 历史缺陷：契约模板发布了 reference_images / reference_audios / reference_videos，
// 但视频运行时只认 image / audio / video，导致参考图既不计费、也不做 SSRF 校验。
// 现在别名已在 video_ref.go 收敛，本测试保证以后新增/改名参考字段时不会再次脱节。
func TestVideoContractRefFieldsHaveRuntimeHome(t *testing.T) {
	tpl, ok := modelfield.Template("video")
	if !ok {
		t.Fatal("字段目录缺少 video 模板")
	}
	declared := make(map[string]bool, len(tpl.Params))
	for _, p := range tpl.Params {
		declared[p.Key] = true
	}
	homes := make(map[string]bool, len(videoRefFolders)+len(videoContractAliases))
	for _, f := range videoRefFolders {
		homes[f.Key] = true
	}
	for _, a := range videoContractAliases {
		homes[a.From] = true
	}
	for _, key := range []string{
		"first_frame", "last_frame",
		"reference_images", "reference_audios", "reference_videos",
	} {
		if !declared[key] {
			t.Fatalf("字段目录 video 模板缺少契约参考字段 %q", key)
		}
		if !homes[key] {
			t.Fatalf("契约字段 %q 在运行时没有归宿（videoRefFolders / videoContractAliases）", key)
		}
	}
}
