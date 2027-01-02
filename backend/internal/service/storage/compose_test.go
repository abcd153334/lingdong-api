package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
)

var (
	_ Composer = (*localStore)(nil)
	_ Composer = (*ossStore)(nil)
)

func TestLocalComposeConcatenatesParts(t *testing.T) {
	ctx := context.Background()
	s := &localStore{root: t.TempDir()}
	partA := bytes.Repeat([]byte("a"), 1024)
	partB := bytes.Repeat([]byte("b"), 2048)
	if err := s.Put(ctx, "works-upload/s1/0", bytes.NewReader(partA), int64(len(partA)), ""); err != nil {
		t.Fatalf("put partA: %v", err)
	}
	if err := s.Put(ctx, "works-upload/s1/1", bytes.NewReader(partB), int64(len(partB)), ""); err != nil {
		t.Fatalf("put partB: %v", err)
	}
	parts := []ComposePart{
		{Ref: Ref{Backend: "none", Key: "works-upload/s1/0"}, Size: int64(len(partA))},
		{Ref: Ref{Backend: "none", Key: "works-upload/s1/1"}, Size: int64(len(partB))},
	}
	if err := s.Compose(ctx, "works/w1/project/a.zip", "application/zip", parts); err != nil {
		t.Fatalf("compose: %v", err)
	}
	rc, size, err := s.Open(ctx, "works/w1/project/a.zip")
	if err != nil {
		t.Fatalf("open composed: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read composed: %v", err)
	}
	want := append(append([]byte{}, partA...), partB...)
	if size != int64(len(want)) || !bytes.Equal(got, want) {
		t.Fatalf("composed mismatch: size=%d got=%d", size, len(got))
	}
}

func TestLocalComposeSizeMismatchCleansUp(t *testing.T) {
	ctx := context.Background()
	s := &localStore{root: t.TempDir()}
	partA := bytes.Repeat([]byte("x"), 64)
	if err := s.Put(ctx, "p0", bytes.NewReader(partA), int64(len(partA)), ""); err != nil {
		t.Fatal(err)
	}
	parts := []ComposePart{
		{Ref: Ref{Key: "p0"}, Size: 128},
		{Ref: Ref{Key: "p0"}, Size: 64},
	}
	if err := s.Compose(ctx, "dest.zip", "", parts); err == nil {
		t.Fatal("expected size mismatch error")
	}
	if _, _, err := s.Open(ctx, "dest.zip"); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("dest should not exist after failure, err=%v", err)
	}
	if entries, err := os.ReadDir(s.root); err != nil {
		t.Fatal(err)
	} else {
		for _, e := range entries {
			if e.Name() != "p0" {
				t.Fatalf("unexpected leftover file: %s", e.Name())
			}
		}
	}
}

func TestLocalComposeCanceled(t *testing.T) {
	s := &localStore{root: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := s.Compose(ctx, "dest.zip", "", []ComposePart{
		{Ref: Ref{Key: "missing0"}, Size: 1},
		{Ref: Ref{Key: "missing1"}, Size: 1},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled, got %v", err)
	}
}

func TestComposeActiveRejectsInvalidShape(t *testing.T) {
	ctx := context.Background()
	if _, err := ComposeActive(ctx, "dest", "", []ComposePart{{Ref: Ref{Key: "only", Backend: "none"}, Size: 10}}); !errors.Is(err, ErrComposeUnsupported) {
		t.Fatalf("single part should be unsupported, got %v", err)
	}
	if _, err := ComposeActive(ctx, "same-key", "", []ComposePart{
		{Ref: Ref{Key: "same-key", Backend: "none"}, Size: 6 << 20},
		{Ref: Ref{Key: "p2", Backend: "none"}, Size: 1},
	}); !errors.Is(err, ErrComposeUnsupported) {
		t.Fatalf("dest key conflict should be unsupported, got %v", err)
	}
}
