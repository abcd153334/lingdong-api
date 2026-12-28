package relay

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"lingdong-api/internal/model"
)

func TestCompileMediaInputAudioDialects(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"听"},{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}]}]}`)

	toURL, err := compileMediaInputBody(body, "application/json", AdapterConfig{MediaInput: &MediaInputConfig{Audio: "data_url"}})
	if err != nil {
		t.Fatalf("raw->data_url: %v", err)
	}
	if !strings.Contains(string(toURL), `"data":"data:audio/wav;base64,UklGRg=="`) {
		t.Fatalf("应生成 Data URL，实际 %s", toURL)
	}

	toRaw, err := compileMediaInputBody(toURL, "application/json", AdapterConfig{MediaInput: &MediaInputConfig{Audio: "base64"}})
	if err != nil {
		t.Fatalf("data_url->raw: %v", err)
	}
	if !strings.Contains(string(toRaw), `"data":"UklGRg=="`) || strings.Contains(string(toRaw), "data:audio/") {
		t.Fatalf("应还原 raw base64，实际 %s", toRaw)
	}
}

func TestCompileMediaInputDefaultKeepsRawBase64(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"mp3"}}]}]}`)
	out, err := compileMediaInputBody(body, "application/json", AdapterConfig{})
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	if !bytes.Equal(out, body) {
		t.Fatalf("默认 base64 渠道不应改写已经是 raw base64 的 body")
	}
}

func TestCompileMediaInputNoMediaUnchanged(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"纯文本"}]}`)
	out, err := compileMediaInputBody(body, "application/json", AdapterConfig{MediaInput: &MediaInputConfig{Audio: "data_url"}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, body) {
		t.Fatalf("无媒体 body 必须原样返回")
	}
}

func TestCompileMediaInputVideoPassThrough(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA"}}]}]}`)
	out, err := compileMediaInputBody(body, "application/json", AdapterConfig{})
	if err != nil || !bytes.Equal(out, body) {
		t.Fatalf("视频块应原样透传: err=%v out=%s", err, out)
	}
	urlBody := []byte(`{"messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"https://cdn.example/v.mp4"}}]}]}`)
	out, err = compileMediaInputBody(urlBody, "application/json", AdapterConfig{})
	if err != nil || !bytes.Equal(out, urlBody) {
		t.Fatalf("URL 视频应原样透传: err=%v out=%s", err, out)
	}
	badBody := []byte(`{"messages":[{"role":"user","content":[{"type":"video_url","video_url":{}}]}]}`)
	if _, err := compileMediaInputBody(badBody, "application/json", AdapterConfig{}); err == nil {
		t.Fatal("缺少 url 的视频块应拒绝")
	}
}

func TestEffectiveMediaInput(t *testing.T) {
	cases := []struct {
		name string
		decl AdapterConfig
		ch   *model.Channel
		want string
	}{
		{"显式 base64 覆盖阿里域名", AdapterConfig{MediaInput: &MediaInputConfig{Audio: "base64"}},
			&model.Channel{BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1"}, AudioWireBase64},
		{"显式 data_url", AdapterConfig{MediaInput: &MediaInputConfig{Audio: "data_url"}},
			&model.Channel{BaseURL: "https://api.openai.com/v1"}, AudioWireDataURL},
		{"dashscope 域名", AdapterConfig{},
			&model.Channel{BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1"}, AudioWireDataURL},
		{"百炼专属 maas 域名", AdapterConfig{},
			&model.Channel{BaseURL: "https://llm-abc.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"}, AudioWireDataURL},
		{"qianwenaiapi 域名", AdapterConfig{},
			&model.Channel{BaseURL: "https://cn-beijing.maas.qianwenaiapi.com/compatible-mode/v1"}, AudioWireDataURL},
		{"非阿里域名", AdapterConfig{}, &model.Channel{BaseURL: "https://api.openai.com/v1"}, AudioWireBase64},
		{"渠道名身份", AdapterConfig{},
			&model.Channel{BaseURL: "https://proxy.example.com/v1", Name: "阿里千问"}, AudioWireDataURL},
		{"preset_group 身份", AdapterConfig{},
			&model.Channel{BaseURL: "https://proxy.example.com/v1", PresetGroup: "builtin.aliyun"}, AudioWireDataURL},
		{"空渠道", AdapterConfig{}, nil, AudioWireBase64},
		{"非法 URL", AdapterConfig{}, &model.Channel{BaseURL: "not a url"}, AudioWireBase64},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EffectiveMediaInput(tc.decl, tc.ch)
			if got.Audio != tc.want {
				t.Fatalf("EffectiveMediaInput = %q, want %q", got.Audio, tc.want)
			}
		})
	}
}

func TestCompileMediaInputAliyunDerived(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"听"},{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}]}]}`)
	aliyun := &model.Channel{BaseURL: "https://llm-abc.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", Name: "阿里千问"}
	decl := AdapterConfig{}
	media := EffectiveMediaInput(decl, aliyun)
	decl.MediaInput = &media
	out, err := compileMediaInputBody(body, "application/json", decl)
	if err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	if !strings.Contains(string(out), `"data":"data:audio/wav;base64,UklGRg=="`) {
		t.Fatalf("应生成 Data URL，实际 %s", out)
	}
	again, err := compileMediaInputBody(out, "application/json", decl)
	if err != nil || !bytes.Equal(again, out) {
		t.Fatalf("二次编译必须幂等: err=%v out=%s", err, again)
	}

	mp3 := []byte(`{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"SUQz","format":"mp3"}}]}]}`)
	outMp3, err := compileMediaInputBody(mp3, "application/json", decl)
	if err != nil || !strings.Contains(string(outMp3), `"data":"data:audio/mpeg;base64,SUQz"`) {
		t.Fatalf("mp3 应生成 audio/mpeg Data URL: err=%v out=%s", err, outMp3)
	}

	explicit := AdapterConfig{MediaInput: &MediaInputConfig{Audio: AudioWireBase64}}
	rawOut, err := compileMediaInputBody(body, "application/json", explicit)
	if err != nil || !bytes.Equal(rawOut, body) {
		t.Fatalf("显式 base64 应保持裸 base64: err=%v out=%s", err, rawOut)
	}

	openaiDecl := AdapterConfig{}
	openaiMedia := EffectiveMediaInput(openaiDecl, &model.Channel{BaseURL: "https://api.openai.com/v1"})
	openaiDecl.MediaInput = &openaiMedia
	plain, err := compileMediaInputBody(body, "application/json", openaiDecl)
	if err != nil || !bytes.Equal(plain, body) {
		t.Fatalf("非阿里渠道应保持原 body: err=%v out=%s", err, plain)
	}
}

func TestParseAdapterConfigMediaInput(t *testing.T) {
	cfg, err := ParseAdapterConfig(json.RawMessage(`{"media_input":{"audio":"data_url"}}`))
	if err != nil || cfg.MediaInput == nil || cfg.MediaInput.Audio != "data_url" {
		t.Fatalf("应解析 media_input: %+v err=%v", cfg, err)
	}
	if _, err := ParseAdapterConfig(json.RawMessage(`{"media_input":{"audio":"bogus"}}`)); err == nil {
		t.Fatal("非法方言值应拒绝")
	}
	for _, raw := range []string{`{"media_input":{"video":"url"}}`, `{"media_input":{"image":"url"}}`} {
		if _, err := ParseAdapterConfig(json.RawMessage(raw)); err == nil {
			t.Fatalf("未实现的方言字段应被严格解码拒绝: %s", raw)
		}
	}
}
