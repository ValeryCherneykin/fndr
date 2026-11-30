package indexer

import (
	"context"
	"maps"
	"slices"
)

type initialCrawlChanges struct {
	remove []string
	added  map[string]struct{}
}

func (ix *Index) rememberInitialChange(remove []string, add []Entry) map[string]struct{} {
	if ix.initial == nil {
		ix.initial = &initialCrawlChanges{}
	}
	changes := ix.initial
	changes.remove = append(changes.remove, remove...)
	if len(add) == 0 {
		return nil
	}
	replace := make(map[string]struct{}, len(add))
	for _, entry := range add {
		replace[entry.Path] = struct{}{}
	}
	if changes.added == nil {
		changes.added = replace
	} else {
		maps.Copy(changes.added, replace)
	}
	return replace
}

type pendingRefresh struct {
	entries []Entry
	changes []indexChange
}

type indexChange struct {
	remove []string
	add    []Entry
}

func (p *pendingRefresh) record(remove []string, add []Entry) {
	// A batch may have already seen the new paths. Remove those copies
	// before replaying this change so the final snapshot contains each once.
	replace := make([]string, 0, len(remove)+len(add))
	replace = append(replace, remove...)
	for _, entry := range add {
		replace = append(replace, entry.Path)
	}
	p.changes = append(p.changes, indexChange{remove: replace, add: slices.Clone(add)})
}

// BeginCrawl cancels the previous run and discards its pending refresh. When the index has entries, the
// new crawl builds a replacement while readers keep using the current entries.
// An empty index publishes batches as they arrive.
func (ix *Index) BeginCrawl(ctx context.Context) *CrawlRun {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.cancelCrawl()
	ctx, cancel := context.WithCancel(ctx)
	ix.crawl = &CrawlRun{ctx: ctx, cancel: cancel}
	if len(ix.entries) != 0 {
		ix.refresh = &pendingRefresh{}
	}
	return ix.crawl
}

// CancelCrawl stops the current run and discards any unpublished entries.
func (ix *Index) CancelCrawl() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.cancelCrawl()
}

func (ix *Index) cancelCrawl() {
	if ix.crawl != nil {
		ix.crawl.cancel()
	}
	ix.crawl, ix.refresh, ix.initial = nil, nil, nil
}

// Refreshing reports whether the current crawl is building a replacement.
func (ix *Index) Refreshing() bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.refresh != nil
}

// AddCrawlBatch accepts entries from the active run and reports whether they
// were published immediately.
func (ix *Index) AddCrawlBatch(run *CrawlRun, batch []Entry) bool {
	if len(batch) == 0 {
		return false
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if run == nil || ix.crawl != run {
		return false
	}
	if ix.refresh != nil {
		ix.refresh.entries = append(ix.refresh.entries, batch...)
		return false
	}
	if ix.initial == nil {
		ix.appendBatch(batch)
		return true
	}

	before := len(ix.entries)
	for _, entry := range batch {
		// A removed directory suppresses its subtree. Added paths are
		// exact matches so the crawl can still find other children.
		if _, added := ix.initial.added[entry.Path]; !added && !underAny(entry.Path, ix.initial.remove) {
			ix.entries = append(ix.entries, entry)
		}
	}
	if len(ix.entries) == before {
		return false
	}
	ix.revision = Revision(lastRevision.Add(1))
	return true
}

// FinishCrawl accepts only the active run. It publishes a replacement if
// complete, or discards an interrupted refresh and preserves the visible index.
func (ix *Index) FinishCrawl(run *CrawlRun, complete bool) (accepted, replaced bool) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if run == nil || ix.crawl != run {
		return false, false
	}
	pending := ix.refresh
	ix.cancelCrawl()
	if pending == nil || !complete {
		return true, false
	}

	next := pending.entries
	for _, change := range pending.changes {
		// No reader has seen next, so replay can compact it in place.
		next = slices.DeleteFunc(next, func(e Entry) bool { return underAny(e.Path, change.remove) })
		next = append(next, change.add...)
	}
	ix.entries = next
	ix.revision = Revision(lastRevision.Add(1))
	return true, true
}
