package relay

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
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
