package indexer

import "slices"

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

// BeginCrawl discards any pending refresh. When the index has entries, the
// new crawl builds a replacement while readers keep using the current entries.
// An empty index publishes batches as they arrive.
func (ix *Index) BeginCrawl() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.refresh = nil
	if len(ix.entries) != 0 {
		ix.refresh = &pendingRefresh{}
	}
}

// Refreshing reports whether the current crawl is building a replacement.
func (ix *Index) Refreshing() bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.refresh != nil
}

// AddCrawlBatch adds entries from the active crawl and reports whether they
// were published immediately. The caller must discard batches from old crawls.
func (ix *Index) AddCrawlBatch(batch []Entry) bool {
	if len(batch) == 0 {
		return false
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.refresh != nil {
		ix.refresh.entries = append(ix.refresh.entries, batch...)
		return false
	}
	ix.appendBatch(batch)
	return true
}

// FinishCrawl publishes a complete replacement and reports whether it did so.
// An interrupted refresh is discarded, preserving the visible index.
func (ix *Index) FinishCrawl(complete bool) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	pending := ix.refresh
	ix.refresh = nil
	if pending == nil || !complete {
		return false
	}

	next := pending.entries
	for _, change := range pending.changes {
		// No reader has seen next, so replay can compact it in place.
		next = slices.DeleteFunc(next, func(e Entry) bool { return underAny(e.Path, change.remove) })
		next = append(next, change.add...)
	}
	ix.entries = next
	ix.revision = Revision(lastRevision.Add(1))
	return true
}
