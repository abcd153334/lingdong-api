package presets

import (
	"testing"

	"lingdong-api/internal/model"
	channelsvc "lingdong-api/internal/service/channel"
)

// 出厂绑定启用的判定表：三条运行时事实缺一不可。
// 这里守的是 C1（认领启用渠道放流）与"全新出厂三步可用"两个方向的回归。
func TestShouldEnableFactoryBinding(t *testing.T) {
	g := presetGroups()[0]
	emptyKeys := model.MustJSON([]string{})
	liveKeys, err := channelsvc.EncryptKeys([]string{"sk-live-0123456789"})
	if err != nil {
		t.Fatalf("构造密文密钥失败: %v", err)
	}
	newChannel := func(group string, status int16, keys model.JSON) *model.Channel {
		return &model.Channel{PresetGroup: group, Status: status, Keys: keys}
	}

	cases := []struct {
		name    string
		ch      *model.Channel
		adopted bool
		want    bool
	}{
		{
			name: "全新出厂渠道：本组+停用+空密钥",
			ch:   newChannel(g.RowGroup(), model.ChannelStatusDisabled, emptyKeys),
			want: true,
		},
		{
			name:    "本次认领的渠道一律不启用（即使停用且空密钥）",
			ch:      newChannel(g.RowGroup(), model.ChannelStatusDisabled, emptyKeys),
			adopted: true,
			want:    false,
		},
		{
			name: "别组渠道不放流",
			ch:   newChannel("builtin.some-other-group", model.ChannelStatusDisabled, emptyKeys),
			want: false,
		},
		{
			name: "运营自建渠道不放流",
			ch:   newChannel("", model.ChannelStatusDisabled, emptyKeys),
			want: false,
		},
		{
			name: "已启用的认领渠道不放流（C1 事故场景）",
			ch:   newChannel(g.RowGroup(), model.ChannelStatusEnabled, liveKeys),
			want: false,
		},
		{
			name: "停用但有密钥的渠道不放流",
			ch:   newChannel(g.RowGroup(), model.ChannelStatusDisabled, liveKeys),
			want: false,
		},
		{
			name: "渠道未匹配到",
			ch:   nil,
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldEnableFactoryBinding(tc.ch, g, tc.adopted); got != tc.want {
				t.Fatalf("shouldEnableFactoryBinding = %v, want %v", got, tc.want)
			}
		})
	}
}
