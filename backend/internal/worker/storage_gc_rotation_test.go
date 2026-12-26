package worker

import "testing"

func TestStorageGCJobRotatesPrefixes(t *testing.T) {
	job := NewStorageGCJob()
	prefixes := []string{"files/", "artifacts/", "icons/", "longterm/", "works/", "works-upload/", "app-default/", "blobs/"}
	want := []string{"files/", "artifacts/", "icons/", "longterm/", "works/", "works-upload/", "app-default/", "blobs/"}
	for i, first := range want {
		got := job.rotatedPrefixes(prefixes)
		if got[0] != first || len(got) != len(prefixes) {
			t.Fatalf("第 %d 轮起始前缀应为 %s，实际 %v", i+1, first, got)
		}
	}
}

func TestStorageGCTableOfKeyCoversWorksUpload(t *testing.T) {
	if got := tableOfKey("works-upload/01ABC/0"); got != "works-upload-chunks" {
		t.Fatalf("works-upload 前缀应映射到分片表，实际 %q", got)
	}
}
