package mutation

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecoverJournalRetriesRename(t *testing.T) {
	dir := tree(t, "a", "b")
	in := Prepare(dir, Plan{{Kind: OpRename, From: "a", To: "first"}, {Kind: OpRename, From: "b", To: "second"}})
	in.PID = 0 // The owner has exited.
	log := BatchLog{Path: filepath.Join(t.TempDir(), "journal"), ID: "rename"}
	if err := log.Begin(in); err != nil {
		t.Fatal(err)
	}
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.Rename(a, first); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(b, in.Ops[1].Temp); err != nil {
		t.Fatal(err)
	}
	checkRecoveryRetry(t, log.Path, in.Ops[1].Temp, second, b, "b")
	if content(t, first) != "a" || !is(first, in.Ops[0].ID) {
		t.Fatal("completed rename changed during recovery")
	}
	batch, ok, err := LastUndoable(log.Path)
	if err != nil || !ok || len(batch.Steps) != 2 {
		t.Fatalf("recovered batch %+v, ok %v, error %v", batch, ok, err)
	}
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}
	if n, err := UndoBatch(log.Path, batch, nil); err != nil || n != 2 || content(t, a) != "a" || content(t, b) != "b" {
		t.Fatalf("undo recovered renames: %d, %v", n, err)
	}
}

func TestRecoverJournalRetriesUndo(t *testing.T) {
	dir := tree(t, "new")
	old, newPath := filepath.Join(dir, "old"), filepath.Join(dir, "new")
	step := took(OpRename, old, newPath, "")
	log := BatchLog{Path: filepath.Join(t.TempDir(), "journal"), ID: "undo"}
	if err := log.Finish([]Step{step}, nil); err != nil {
		t.Fatal(err)
	}
	if err := appendRecord(log.Path, record{Undoing: &undoing{ID: log.ID, PID: 0}}); err != nil {
		t.Fatal(err)
	}
	temp := undoTemp(step, 0, 0)
	if err := os.Rename(newPath, temp); err != nil {
		t.Fatal(err)
	}
	checkRecoveryRetry(t, log.Path, temp, old, newPath, "new")
}

func checkRecoveryRetry(t *testing.T, path, temp, target, other, original string) {
	t.Helper()
	if err := os.WriteFile(target, []byte("target occupant"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, other)
	if _, err := RecoverJournal(path); err == nil {
		t.Fatal("missing recovery conflict")
	}
	if content(t, temp) != original || content(t, target) != "target occupant" || content(t, other) != "x" {
		t.Fatal("conflict changed an existing file")
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if r, err := RecoverJournal(path); err != nil || r.Fixed != 1 || r.Cut != 1 {
		t.Fatalf("retry: %+v, %v", r, err)
	}
	if content(t, target) != original || content(t, other) != "x" {
		t.Fatal("retry misplaced a file")
	}
	if r, err := RecoverJournal(path); err != nil || r != (Recovery{}) {
		t.Fatalf("third recovery: %+v, %v", r, err)
	}
}
