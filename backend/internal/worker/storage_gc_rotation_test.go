package worker

import "testing"

func TestStorageGCJobRotatesPrefixes(t *testing.T) {
	job := NewStorageGCJob()
	prefixes := []string{"files/", "artifacts/", "icons/", "longterm/", "works/", "app-default/", "blobs/"}
	want := []string{"files/", "artifacts/", "icons/", "longterm/", "works/", "app-default/", "blobs/"}
	for i, first := range want {
		got := job.rotatedPrefixes(prefixes)
		if got[0] != first || len(got) != len(prefixes) {
			t.Fatalf("第 %d 轮起始前缀应为 %s，实际 %v", i+1, first, got)
		}
	}
}
