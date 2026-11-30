package indexer

import (
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// Revision identifies a published snapshot within this process. Compare
// revisions for equality. The zero revision denotes an untouched empty Index.
type Revision uint64

var lastRevision atomic.Uint64

// Index is the in-memory list of entries: filled by a crawl, changed by file
// operations, read by search.
//
// The design rule is that a Snapshot never changes. Search takes one under
// the lock in constant time and then scans it with no lock held, so typing
// stays fast while a crawl or a file operation is running. To keep that rule:
//
//   - Add appends. It writes only past the end of every existing snapshot.
//   - Update builds a new array (copy-on-write) and swaps it in. Old
//     snapshots keep pointing at the old array, which nobody writes again.
//   - A refresh builds a separate array and publishes it when complete.
//
// The zero value is an empty index ready to use. An Index must not be copied
// after first use, because it contains a mutex.
type Index struct {
	// mu guards the revision, the entries slice header and crawl state.
	// Published entries are immutable.
	//
	// A plain Mutex rather than an RWMutex: Snapshot, Len and Add hold it for
	// nanoseconds, and for sections that short RWMutex's extra bookkeeping
	// costs more than the reader parallelism it buys.
	mu       sync.Mutex
	entries  []Entry
	revision Revision
	crawl    *CrawlRun
	refresh  *pendingRefresh
	initial  *initialCrawlChanges
}

// Add appends a batch to the index. The batch slice itself is not retained,
// so the caller may reuse it.
func (ix *Index) Add(batch []Entry) {
	if len(batch) == 0 {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.appendBatch(batch)
}

func (ix *Index) appendBatch(batch []Entry) {
	ix.entries = append(ix.entries, batch...)
	ix.revision = Revision(lastRevision.Add(1))
}

// Update reflects file operations in the index: it removes every entry at or
// below each path in remove, then appends add. Paths in remove must be
// absolute and cleaned, like Entry.Path.
//
// Removing a directory removes its whole subtree, so the operations map
// directly:
//
//	create:  Update(nil, created)
//	delete:  Update([]string{path}, nil)
//	rename:  Update([]string{oldPath}, entriesUnderNewPath)
//
// With nothing to remove, Update is a plain append and costs only the new
// entries. With removals it copies the surviving entries into a new array:
// about 7 ms and one 40 MB allocation per million entries on an M-series
// Mac (see BenchmarkIndexUpdate), held under the lock. That is acceptable
// because removals come from user actions, not from typing. If profiling
// ever shows that pause, the copy can move outside the lock.
func (ix *Index) Update(remove []string, add []Entry) {
	if len(remove) == 0 && len(add) == 0 {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()

	var replace map[string]struct{}
	switch {
	case ix.refresh != nil:
		ix.refresh.record(remove, add)
	case ix.crawl != nil:
		replace = ix.rememberInitialChange(remove, add)
	}
	if len(remove) == 0 && len(replace) == 0 {
		ix.appendBatch(add)
		return
	}

	var kept []Entry
	for i := range ix.entries {
		entry := ix.entries[i]
		if _, replaced := replace[entry.Path]; replaced || underAny(entry.Path, remove) {
			// A fresh array keeps existing snapshots immutable. Allocate
			// only when a visible entry actually needs to be removed.
			if kept == nil {
				kept = make([]Entry, 0, len(ix.entries)+len(add)-1)
				kept = append(kept, ix.entries[:i]...)
			}
		} else if kept != nil {
			kept = append(kept, entry)
		}
	}
	if kept == nil {
		if len(add) != 0 {
			ix.appendBatch(add)
		}
		return
	}
	kept = append(kept, add...)
	ix.entries = kept
	ix.revision = Revision(lastRevision.Add(1))
}

// Snapshot returns the current entries. The result is read-only and never
// changes after later writes or refreshes.
func (ix *Index) Snapshot() []Entry {
	entries, _ := ix.SnapshotWithRevision()
	return entries
}

// SnapshotWithRevision returns the read-only entries and their revision from
// the same instant.
func (ix *Index) SnapshotWithRevision() ([]Entry, Revision) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	// The three-index slice caps the capacity at the length. Without it, an
	// append to the snapshot by the caller would write into the spare
	// capacity of the shared array, exactly where the next Add writes: a
	// data race and corrupted entries. With it, such an append is forced to
	// copy to a fresh array.
	n := len(ix.entries)
	return ix.entries[:n:n], ix.revision
}

// Revision returns the current revision without taking a snapshot.
func (ix *Index) Revision() Revision {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.revision
}

// Len returns the current number of entries.
func (ix *Index) Len() int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return len(ix.entries)
}

// underAny reports whether path is one of roots or lies below one of them.
//
// It is linear in len(roots), which is fine for user actions that touch a
// handful of paths. A burst of thousands of removals (a watcher after
// `git checkout`) would want sorted roots and a binary search instead.
func underAny(path string, roots []string) bool {
	for _, r := range roots {
		if path == r || IsBelow(path, r) {
			return true
		}
	}
	return false
}

// IsBelow reports whether path lies strictly below dir. Both must be absolute
// and cleaned.
func IsBelow(path, dir string) bool {
	if dir == "" || len(path) <= len(dir) || !strings.HasPrefix(path, dir) {
		return false
	}
	// A prefix match alone is not enough: /a/foobar is not below /a/foo. The
	// byte after the prefix has to be a separator, unless dir already ends
	// with one, which in a cleaned path happens only for the root "/".
	return dir[len(dir)-1] == filepath.Separator || path[len(dir)] == filepath.Separator
}
