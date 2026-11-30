package indexer

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func TestCrawlRequestStreamsBatchesAndFinalResult(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	writeFile(t, path, "")

	batches, done := (CrawlRequest{Root: root}).Start(t.Context())
	var found []Entry
	for batch := range batches {
		found = append(found, batch...)
	}
	result, ok := <-done
	if !ok || result.Err != nil || result.Stats.Entries != 1 {
		t.Fatalf("final result = %+v, received = %v", result, ok)
	}
	if got := paths(found); !slices.Equal(got, []string{path}) {
		t.Errorf("crawl returned %q, want %q", got, path)
	}
	if _, ok := <-done; ok {
		t.Error("crawl produced another final result")
	}
}

func TestCrawlRequestCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	batches, done := (CrawlRequest{Root: filepath.Join(t.TempDir(), "missing")}).Start(ctx)
	result := <-done
	if !errors.Is(result.Err, context.Canceled) {
		t.Errorf("final error = %v, want context.Canceled", result.Err)
	}
	if _, ok := <-batches; ok {
		t.Error("canceled crawl produced a batch")
	}
}
