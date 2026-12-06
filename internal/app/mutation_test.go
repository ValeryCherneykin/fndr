package app_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ValeryCherneykin/fndr/internal/app"
	"github.com/ValeryCherneykin/fndr/internal/mutation"
)

type rejectPrepared struct{ err error }

func (rejectPrepared) Begin(mutation.Intent) error                { return nil }
func (log rejectPrepared) Prepared([]mutation.PreparedFile) error { return log.err }
func (rejectPrepared) Finish([]mutation.Step, []int) error        { return nil }

func TestExecuteMutationIndexesPartialPlan(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "before.txt"), filepath.Join(dir, "after.txt")
	if err := os.WriteFile(from, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan := mutation.Plan{
		{Kind: mutation.OpRename, From: "before.txt", To: "after.txt"},
		{Kind: mutation.OpCreate, To: "never-created.txt"},
	}
	refused := errors.New("prepared record refused")
	got, err := app.ExecuteMutation(t.Context(), dir, plan, nil, nil, rejectPrepared{err: refused}, nil)
	if !errors.Is(err, refused) {
		t.Fatalf("error = %v, want %v", err, refused)
	}
	if len(got.Steps) != 1 || got.Steps[0].Kind != mutation.OpRename {
		t.Fatalf("steps = %+v, want the completed rename", got.Steps)
	}
	if !slices.Equal(got.Remove, []string{from}) || len(got.Add) != 1 || got.Add[0].Path != to {
		t.Fatalf("remove = %v, add = %v, want only %q → %q", got.Remove, got.Add, from, to)
	}
	if _, err := os.Lstat(filepath.Join(dir, "never-created.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed create destination: %v", err)
	}
}

func TestExecuteMutationIndexesSharedNewParentOnce(t *testing.T) {
	dir := t.TempDir()
	plan := mutation.Plan{
		{Kind: mutation.OpCreate, To: "docs/a.txt"},
		{Kind: mutation.OpCreate, To: "docs/b.txt"},
	}
	got, err := app.ExecuteMutation(t.Context(), dir, plan, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(got.Add))
	for _, entry := range got.Add {
		path, err := filepath.Rel(dir, entry.Path)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	slices.Sort(paths)
	want := []string{"docs", "docs/a.txt", "docs/b.txt"}
	if !slices.Equal(paths, want) || len(got.Remove) != 0 {
		t.Fatalf("add = %v, remove = %v, want add = %v only", paths, got.Remove, want)
	}
}
