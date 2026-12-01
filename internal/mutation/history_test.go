package mutation

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/ValeryCherneykin/fndr/internal/journal"
)

// TestLastBatch: the newest batch not undone; a record no fndr wrote (or
// a newer one did) is passed over, not the end of the rest.
func TestLastBatch(t *testing.T) {
	enc := func(r record) []byte { b, _ := json.Marshal(r); return b } //nolint:errcheck // test
	a := Batch{ID: "a", Steps: []Step{{Kind: OpCreate, To: "/x"}}}
	b := Batch{ID: "b", Steps: a.Steps}
	recs := [][]byte{enc(record{Batch: &a}), []byte("{not json"), enc(record{Batch: &b}), enc(record{Undone: "b"}), []byte(`{"future":1}`)}
	if got, ok := lastBatch(recs); !ok || got.ID != "a" {
		t.Errorf("got %q %v, want a", got.ID, ok)
	}
	if _, ok := lastBatch(append(recs, enc(record{Undone: "a"}))); ok {
		t.Error("both undone, and something offered")
	}
}

// TestCutOff: a change begun and ended is not cut off; one only begun is.
func TestCutOff(t *testing.T) {
	enc := func(r record) []byte { b, _ := json.Marshal(r); return b } //nolint:errcheck // test
	recs := [][]byte{
		enc(record{Begin: &begun{ID: "a"}}),
		enc(record{Begin: &begun{ID: "b"}}),
		enc(record{Batch: &Batch{ID: "a"}}),
		[]byte("{torn"),
	}
	if got := cutOff(recs); len(got) != 1 || got[0].ID != "b" {
		t.Errorf("cut off: %+v, want b alone", got)
	}
}

// TestUndosCutOff: an undo is over once undone or put right; a second
// undo of the same batch begun after is a new one.
func TestUndosCutOff(t *testing.T) {
	enc := func(r record) []byte { b, _ := json.Marshal(r); return b } //nolint:errcheck // test
	steps := []Step{{Kind: OpRename, From: "/a", To: "/b"}}
	recs := [][]byte{
		enc(record{Batch: &Batch{ID: "x", Steps: steps}}),
		enc(record{Undoing: &undoing{ID: "x", PID: 1}}),
		enc(record{Recovered: "x"}),
		enc(record{Batch: &Batch{ID: "y", Steps: steps}}),
		enc(record{Undoing: &undoing{ID: "y", PID: 2}}),
		enc(record{Undone: "y"}),
		enc(record{Undoing: &undoing{ID: "x", PID: 3}}),
	}
	if got := undosCutOff(recs[:len(recs)-1]); len(got) != 0 {
		t.Errorf("all over, and %+v", got)
	}
	if got := undosCutOff(recs); len(got) != 1 || got[0].ID != "x" || got[0].PID != 3 || len(got[0].steps) != 1 {
		t.Errorf("x begun again: %+v", got)
	}
}

// These payloads use the on-disk v1.2.0 schema independently of the current writer.
func TestLastUndoableReadsLegacyBatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal")
	raw := []byte(`{"batch":{"id":"legacy","time":"2026-11-15T12:00:00Z","steps":[{"kind":"rename","from":"/old","to":"/new","id":{"dev":2,"ino":3}}]}}`)
	if err := journal.Append(path, raw); err != nil {
		t.Fatal(err)
	}
	b, ok, err := LastUndoable(path)
	if err != nil || !ok || b.ID != "legacy" || b.Time.IsZero() || len(b.Steps) != 1 {
		t.Fatalf("batch %+v, ok %v, error %v", b, ok, err)
	}
	want := Step{Kind: OpRename, From: "/old", To: "/new", ID: FileID{Dev: 2, Ino: 3}}
	if b.Steps[0] != want {
		t.Fatalf("step %+v, want %+v", b.Steps[0], want)
	}
}
