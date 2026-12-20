package protocol

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestChannelParseAndBuild(t *testing.T) {
	if got := ParseChannel(ProjectChannel("01PROJECT", ChannelDoc)); got == nil ||
		got.Scope != "project" || got.ProjectID != "01PROJECT" || got.Kind != ChannelDoc {
		t.Fatalf("project channel 解析失败: %+v", got)
	}
	if got := ParseChannel(UserNotifyChannel(42)); got == nil || got.Scope != "user" || got.UserID != 42 {
		t.Fatalf("user channel 解析失败: %+v", got)
	}
	for _, bad := range []string{"", "project::doc", "project:abc:unknown", "user:0:notify", "user:x:notify"} {
		if got := ParseChannel(bad); got != nil {
			t.Fatalf("%q 应非法，实际 %+v", bad, got)
		}
	}
}

func TestDocUpdateFrameRoundTrip(t *testing.T) {
	frame, err := EncodeDocUpdateFrame("01PROJECT", []byte{1, 2, 3})
	if err != nil {
		t.Fatalf("编码失败: %v", err)
	}
	pid, update, err := DecodeDocUpdateFrame(frame)
	if err != nil || pid != "01PROJECT" || string(update) != string([]byte{1, 2, 3}) {
		t.Fatalf("解码失败: pid=%q update=%v err=%v", pid, update, err)
	}
	for _, bad := range [][]byte{{}, {1}, {2, 1, 1, 'a'}, {1, 1, 5, 'a'}} {
		if _, _, err := DecodeDocUpdateFrame(bad); !errors.Is(err, ErrMalformedFrame) {
			t.Fatalf("%v 应返回 ErrMalformedFrame，实际 %v", bad, err)
		}
	}
	if _, err := EncodeDocUpdateFrame("", nil); !errors.Is(err, ErrMalformedFrame) {
		t.Fatal("空 projectId 必须失败")
	}
}

func TestFrameJSONContract(t *testing.T) {
	seq := int64(7)
	f := RealtimeFrame{
		Type:      FrameChat,
		Channel:   ProjectChannel("01P", ChannelChat),
		ProjectID: "01P",
		Seq:       &seq,
		Payload:   json.RawMessage(`{"x":1}`),
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var back RealtimeFrame
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Type != FrameChat || back.Channel != "project:01P:chat" || back.Seq == nil || *back.Seq != 7 {
		t.Fatalf("帧往返不一致: %+v", back)
	}
	if ef := NewErrorFrame(ErrForbidden, "denied", "req-1"); ef.Error == nil || ef.Error.Code != ErrForbidden || ef.ID != "req-1" {
		t.Fatalf("错误帧格式错误: %+v", ef)
	}
}
