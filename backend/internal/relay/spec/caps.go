package spec

import (
	"lingdong-api/internal/apidoc"
	"sort"
)

// Caps 由端点键派生能力矩阵（单一真相源：不单独声明 caps）。
func (s *Spec) Caps() []string {
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	add := func(c string) {
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for key := range s.Endpoints {
		if IsPollKey(key) {
			continue
		}
		fact, ok := apidoc.SpecEndpointByKey(key)
		if !ok {
			continue
		}
		switch fact.Key {
		case "chat/completions", "completions", "responses":
			add("text")
		case "embeddings", "rerank":
			add("embedding")
		case "images/generations":
			add("image")
		case "images/edits", "images/variations":
			add("image")
			add("edit_image")
		case "audio/speech":
			add("tts")
		case "audio/transcriptions", "audio/translations":
			add("asr")
		case "audio/captions":
			add("audioCaption")
		case "audio/music/generations":
			add("music")
		case "video/generations":
			add("video")
		case "moderations":
			add("passthrough")
		}
	}
	sort.Strings(out)
	return out
}

// SupportsEndpointKey 判断规格是否声明了该端点（同步/异步提交键）。
func (s *Spec) SupportsEndpointKey(key string) bool {
	_, ok := s.Endpoints[key]
	return ok
}

// AsyncEndpointKeys 返回全部**任务态**异步提交端点键（按字典序，保证调度稳定）。
//
// 明确排除 bridge 端点：桥接是"在本次同步请求内等完"，没有平台任务行可挂，
// 若把它算成异步端点，AsyncEndpoints() 会为一份纯桥接规格返回非空 ——
// 于是任务链路会把视频/音乐任务派给一个根本不会产生 task_id 的端点。
func (s *Spec) AsyncEndpointKeys() []string {
	out := make([]string, 0, 2)
	for key, ep := range s.Endpoints {
		if IsPollKey(key) || ep.Async.IsBridge() || ep.Async == nil {
			continue
		}
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// ClampName 把任意字符串裁剪成可安全用于 Header/文件名标识的形式。
func ClampName(s string) string { return clampName.ReplaceAllString(s, "-") }
