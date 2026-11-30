package indexer

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestRefreshPublishesOrderedFileChanges(t *testing.T) {
	var ix Index
	ix.Add(entries("/old", "/keep"))
	before, beforeRevision := ix.SnapshotWithRevision()
	run := ix.BeginCrawl(t.Context())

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

	if ix.AddCrawlBatch(run, entries("/old", "/middle", "/new", "/keep", "/gone", "/extra")) {
		t.Fatal("refresh batch was published before completion")
	}
	if got := ix.Revision(); got != liveRevision {
		t.Fatalf("staging changed the visible revision: %d -> %d", liveRevision, got)
	}
	if accepted, replaced := ix.FinishCrawl(run, true); !accepted || !replaced || ix.Refreshing() {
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
	run := ix.BeginCrawl(t.Context())
	ix.AddCrawlBatch(run, entries("/staged"))
	ix.Update([]string{"/old"}, entries("/new"))
	revision := ix.Revision()

	if accepted, replaced := ix.FinishCrawl(run, false); !accepted || replaced || ix.Refreshing() {
		t.Fatal("canceled refresh published or retained its staging state")
	}
	if got, want := paths(ix.Snapshot()), []string{"/new"}; !slices.Equal(got, want) || ix.Revision() != revision {
		t.Errorf("after cancel: paths %q, revision %d; want %q at %d", got, ix.Revision(), want, revision)
	}
}

func TestFirstCrawlPublishesBatchesImmediately(t *testing.T) {
	var ix Index
	run := ix.BeginCrawl(t.Context())
	if ix.Refreshing() || !ix.AddCrawlBatch(run, entries("/first")) {
		t.Fatal("first batch was staged instead of published")
	}
	first, revision := ix.SnapshotWithRevision()
	if got, want := paths(first), []string{"/first"}; !slices.Equal(got, want) || revision == 0 {
		t.Fatalf("first batch: paths %q, revision %d", got, revision)
	}
	if accepted, replaced := ix.FinishCrawl(run, true); !accepted || replaced || ix.Revision() != revision {
		t.Error("first crawl republished its already visible entries")
	}
}

func TestFirstCrawlKeepsFileChangesAcrossLateBatches(t *testing.T) {
	var ix Index
	run := ix.BeginCrawl(t.Context())
	ix.AddCrawlBatch(run, entries("/old/seen", "/new/seen"))
	before := ix.Snapshot()
	ix.Update([]string{"/old"}, entries("/new", "/new/seen"))
	ix.Update(nil, entries("/made"))
	revision := ix.Revision()

	if ix.AddCrawlBatch(run, entries("/old/late", "/new/seen", "/made")) || ix.Revision() != revision {
		t.Fatal("a batch containing only obsolete or duplicate paths changed the visible snapshot")
	}
	if !ix.AddCrawlBatch(run, entries("/new/other", "/made/child", "/unrelated")) {
		t.Fatal("unaffected entries did not become visible during the first crawl")
	}
	want := []string{"/new", "/new/seen", "/made", "/new/other", "/made/child", "/unrelated"}
	if got := paths(ix.Snapshot()); !slices.Equal(got, want) {
		t.Errorf("first crawl: got %q, want %q", got, want)
	}
	if got := paths(before); !slices.Equal(got, []string{"/old/seen", "/new/seen"}) {
		t.Errorf("original snapshot changed: %q", got)
	}
}

func TestReplacedCrawlCannotPublish(t *testing.T) {
	var ix Index
	ix.Add(entries("/visible"))
	old := ix.BeginCrawl(t.Context())
	ix.AddCrawlBatch(old, entries("/discarded"))
	current := ix.BeginCrawl(t.Context())
	ix.AddCrawlBatch(current, entries("/current"))

	_, done := old.Start(CrawlRequest{})
	if err := (<-done).Err; !errors.Is(err, context.Canceled) {
		t.Errorf("replaced run ended with %v, want context.Canceled", err)
	}
	ix.AddCrawlBatch(old, entries("/late"))
	if accepted, _ := ix.FinishCrawl(old, true); accepted {
		t.Fatal("replaced run was allowed to finish the current refresh")
	}
	if accepted, replaced := ix.FinishCrawl(current, true); !accepted || !replaced {
		t.Fatal("the current run did not publish")
	}
	if got, want := paths(ix.Snapshot()), []string{"/current"}; !slices.Equal(got, want) {
		t.Errorf("published %q, want %q", got, want)
	}
}
