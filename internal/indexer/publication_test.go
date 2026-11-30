package indexer

import (
	"slices"
	"testing"
)

func TestRefreshPublishesOrderedFileChanges(t *testing.T) {
	var ix Index
	ix.Add(entries("/old", "/keep"))
	before, beforeRevision := ix.SnapshotWithRevision()
	ix.BeginCrawl()

	ix.Update([]string{"/old"}, entries("/middle"))
	ix.Update([]string{"/middle"}, entries("/new"))
	// The saved snapshot missed /gone, but the delayed crawl found it.
	ix.Update([]string{"/gone"}, nil)
	live, liveRevision := ix.SnapshotWithRevision()
	if got, want := paths(live), []string{"/keep", "/new"}; !slices.Equal(got, want) {
		t.Fatalf("during refresh: got %q, want %q", got, want)
	}
	if liveRevision == beforeRevision {
		t.Fatal("live changes left the old revision")
	}

	if ix.AddCrawlBatch(entries("/old", "/middle", "/new", "/keep", "/gone", "/extra")) {
		t.Fatal("refresh batch was published before completion")
	}
	if got := ix.Revision(); got != liveRevision {
		t.Fatalf("staging changed the visible revision: %d -> %d", liveRevision, got)
	}
	if !ix.FinishCrawl(true) || ix.Refreshing() {
		t.Fatal("complete refresh did not publish and clear its staging state")
	}
	published, publishedRevision := ix.SnapshotWithRevision()
	if got, want := paths(published), []string{"/keep", "/extra", "/new"}; !slices.Equal(got, want) {
		t.Errorf("published: got %q, want %q", got, want)
	}
	if publishedRevision == liveRevision {
		t.Error("publication kept the previous revision")
	}
	if got, want := paths(before), []string{"/old", "/keep"}; !slices.Equal(got, want) {
		t.Errorf("original snapshot changed: got %q, want %q", got, want)
	}
}

func TestCanceledRefreshPreservesLiveChanges(t *testing.T) {
	var ix Index
	ix.Add(entries("/old"))
	ix.BeginCrawl()
	ix.AddCrawlBatch(entries("/staged"))
	ix.Update([]string{"/old"}, entries("/new"))
	revision := ix.Revision()

	if ix.FinishCrawl(false) || ix.Refreshing() {
		t.Fatal("canceled refresh published or retained its staging state")
	}
	if got, want := paths(ix.Snapshot()), []string{"/new"}; !slices.Equal(got, want) || ix.Revision() != revision {
		t.Errorf("after cancel: paths %q, revision %d; want %q at %d", got, ix.Revision(), want, revision)
	}
}

func TestFirstCrawlPublishesBatchesImmediately(t *testing.T) {
	var ix Index
	ix.BeginCrawl()
	if ix.Refreshing() || !ix.AddCrawlBatch(entries("/first")) {
		t.Fatal("first batch was staged instead of published")
	}
	first, revision := ix.SnapshotWithRevision()
	if got, want := paths(first), []string{"/first"}; !slices.Equal(got, want) || revision == 0 {
		t.Fatalf("first batch: paths %q, revision %d", got, revision)
	}
	if ix.FinishCrawl(true) || ix.Revision() != revision {
		t.Error("first crawl republished its already visible entries")
	}
}
