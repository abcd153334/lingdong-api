package adapters

import "testing"

func TestParseUpstreamModelsShapes(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "openai data",
			body: `{"object":"list","data":[{"id":"gpt-4o","name":"GPT-4o","owned_by":"openai"},{"id":"gpt-4o-mini"}]}`,
			want: []string{"gpt-4o", "gpt-4o-mini"},
		},
		{
			name: "models",
			body: `{"models":[{"name":"b-model"},{"id":"a-model"}]}`,
			want: []string{"a-model", "b-model"},
		},
		{
			name: "top level array",
			body: `["z-model",{"id":"a-model"}]`,
			want: []string{"a-model", "z-model"},
		},
		{
			name: "duplicate and empty",
			body: `{"data":[{"id":"a"},{"id":"a"},{},{"id":""}]}`,
			want: []string{"a"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseUpstreamModels([]byte(tc.body))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("len=%d want %d: %+v", len(got), len(tc.want), got)
			}
			for i := range tc.want {
				if got[i].ID != tc.want[i] {
					t.Fatalf("got[%d]=%q want %q", i, got[i].ID, tc.want[i])
				}
			}
		})
	}
}
