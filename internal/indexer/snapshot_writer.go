package indexer

import "sync"

// SnapshotWriter saves the latest queued snapshot of one cache file.
// Its zero value is ready to use. It must not be copied after first use.
type SnapshotWriter struct {
	mu      sync.Mutex
	pending *snapshotWrite

	writeMu sync.Mutex
	err     error
}

type snapshotWrite struct {
	path  string
	saved Saved
}

// Queue replaces any pending snapshot without waiting for disk I/O. Entries
// must remain read-only, as with entries returned by Index.Snapshot.
func (w *SnapshotWriter) Queue(path string, saved Saved) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = &snapshotWrite{path: path, saved: saved}
}

// Flush waits for an in-flight write, then saves the latest pending
// snapshot. When no snapshot is pending it returns the last write's error.
// Call Flush after the last Queue to finish saving on shutdown.
func (w *SnapshotWriter) Flush() error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()

	w.mu.Lock()
	next := w.pending
	w.pending = nil
	w.mu.Unlock()

	if next != nil {
		w.err = Save(next.path, next.saved)
	}
	return w.err
}
