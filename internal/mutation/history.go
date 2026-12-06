package mutation

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ValeryCherneykin/fndr/internal/journal"
)

// Batch is a change carried out: one write, one rename.
type Batch struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Steps []Step    `json:"steps"`
}

// begun is a change about to start, as it will run.
type begun struct {
	ID     string    `json:"id"`
	Time   time.Time `json:"time"`
	Intent Intent    `json:"intent"`
}

type preparedWrite struct {
	Batch string         `json:"batch"`
	Files []PreparedFile `json:"files"`
}

// undoing is an undo about to start: the batch, and the process that
// undoes it, whose temporary names a crash may leave (RecoverUndo).
type undoing struct {
	ID  string `json:"id"`
	PID int    `json:"pid"`
}

type record struct {
	Pending   []int          `json:"pending,omitempty"` // operation indices still staged when Batch was written
	Begin     *begun         `json:"begin,omitempty"`
	Prepared  *preparedWrite `json:"prepared,omitempty"`
	Batch     *Batch         `json:"batch,omitempty"`
	Undoing   *undoing       `json:"undoing,omitempty"`
	Undone    string         `json:"undone,omitempty"`
	Recovered string         `json:"recovered,omitempty"`
}

// BatchLog writes transaction records for a single operation.
type BatchLog struct{ Path, ID string }

// Begin writes down in, the change id is about to make, before it starts:
// called from the change's command, as it writes and syncs to the disk.
// With no journal, nothing: a crash then loses only the undo.
func (j BatchLog) Begin(in Intent) error {
	if j.Path == "" {
		return nil
	}
	return appendRecord(j.Path, record{Begin: &begun{ID: j.ID, Time: time.Now(), Intent: in}})
}

// Finish records completed steps for undo, including a partially applied batch.
func (j BatchLog) Finish(steps []Step, pending []int) error {
	if j.Path == "" {
		return nil
	}
	return appendRecord(j.Path, record{Pending: pending, Batch: &Batch{ID: j.ID, Time: time.Now(), Steps: steps}})
}

// Prepared records file identities for recovery before writes reach their destinations.
func (j BatchLog) Prepared(files []PreparedFile) error {
	if j.Path == "" {
		return nil
	}
	if err := appendRecord(j.Path, record{Prepared: &preparedWrite{Batch: j.ID, Files: files}}); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	return nil
}

// appendRecord writes rec to the journal at path, its folder made if new.
func appendRecord(path string, rec record) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return journal.Append(path, data)
}

// lastBatch returns the newest batch of recs not undone yet. A record it
// cannot read, written by a newer fndr, say, is passed over, not a reason
// to lose the rest.
func lastBatch(recs [][]byte) (Batch, bool) {
	undone := map[string]bool{}
	var batches []Batch
	for _, data := range recs {
		var r record
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		switch {
		case r.Batch != nil && len(r.Batch.Steps) > 0: // one that did nothing is nothing to undo
			batches = append(batches, *r.Batch)
		case r.Undone != "":
			undone[r.Undone] = true
		}
	}
	for i := len(batches) - 1; i >= 0; i-- {
		if !undone[batches[i].ID] {
			return batches[i], true
		}
	}
	return Batch{}, false
}

// LastUndoable returns the newest completed batch still available for undo.
func LastUndoable(path string) (Batch, bool, error) {
	recs, err := journal.Read(path)
	if err != nil {
		return Batch{}, false, err
	}
	b, ok := lastBatch(recs)
	return b, ok, nil
}

// UndoBatch journals an undo before changing the filesystem. An empty path keeps undo in memory.
func UndoBatch(path string, b Batch, trash *Trash) (int, error) {
	if path != "" {
		// Written down first, as a change is: an undo cut off leaves
		// hidden names that only this says where to find.
		if err := appendRecord(path, record{Undoing: &undoing{ID: b.ID, PID: os.Getpid()}}); err != nil {
			return 0, fmt.Errorf("journal: %w", err)
		}
	}
	n, err := Undo(b.Steps, trash)
	// Marked undone even in part: what could not go back has changed
	// since, and a second ctrl+z would only find it changed again;
	// the one before it is what is offered next.
	if path != "" {
		if jerr := appendRecord(path, record{Undone: b.ID}); jerr != nil && err == nil {
			err = fmt.Errorf("undone, but not written down: %w", jerr)
		}
	}
	return n, err
}
