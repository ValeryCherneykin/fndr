package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ValeryCherneykin/fndr/internal/indexer"
	"github.com/ValeryCherneykin/fndr/internal/mutation"
)

func TestReconcileMutationRechecksStrandedRenameSources(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.txt")
	replaced := filepath.Join(dir, "replaced.txt")
	if err := os.WriteFile(replaced, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	var ix indexer.Index
	ix.Update(nil, []indexer.Entry{
		indexer.NewEntry(missing, 1, 0, false),
		indexer.NewEntry(replaced, 1, 0, false),
	})
	err := &mutation.RenameRollbackError{Entries: []mutation.InterruptedRename{{From: missing}, {From: replaced}}}
	got := reconcileMutation(mutation.Result{}, err, nil, nil)
	if !slices.Equal(got.Remove, []string{missing, replaced}) {
		t.Fatalf("remove = %v", got.Remove)
	}
	ix.Update(got.Remove, got.Add)
	snap := ix.Snapshot()
	if len(snap) != 1 || snap[0].Path != replaced || snap[0].Size != int64(len("replacement")) {
		t.Fatalf("index after rollback failure = %+v", snap)
	}
}
