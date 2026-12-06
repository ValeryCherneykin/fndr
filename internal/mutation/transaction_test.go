package mutation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ValeryCherneykin/fndr/internal/journal"
)

func TestExecuteCanceledCopyCleanup(t *testing.T) {
	for _, mode := range []struct {
		name        string
		failCleanup bool
	}{
		{name: "removed"},
		{name: "permission denied", failCleanup: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			if mode.failCleanup && os.Geteuid() == 0 {
				t.Skip("root can remove entries from a read-only directory")
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "source"), []byte("copy data"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			before := crashPoint
			t.Cleanup(func() { crashPoint = before })
			t.Cleanup(func() {
				if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // restore directory access for test cleanup
					t.Error(err)
				}
			})
			publishChecks := 0
			crashPoint = func() {
				publishChecks++
				if publishChecks != 3 {
					return
				}
				if mode.failCleanup {
					if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // allow lookup but deny removal
						t.Fatal(err)
					}
				}
				cancel()
			}
			log := BatchLog{Path: filepath.Join(t.TempDir(), "journal"), ID: "copy"}
			plan := Plan{
				{Kind: OpCopy, From: "source", To: "first"},
				{Kind: OpCopy, From: "source", To: "second"},
			}
			result, err := Execute(ctx, dir, plan, nil, nil, log)
			if !errors.Is(err, context.Canceled) || result.JournalErr != nil || len(result.Steps) != 1 {
				t.Fatalf("Execute: %+v, %v; want one completed step and cancellation", result, err)
			}
			cleanup, failed := errors.AsType[*CleanupError](err)
			if failed != mode.failCleanup {
				t.Fatalf("cleanup failure = %v; want %v (Execute: %v)", failed, mode.failCleanup, err)
			}
			pending := leftovers(t, dir)
			if failed {
				if !errors.Is(err, os.ErrPermission) || len(pending) != 1 || pending[0] != cleanup.Path {
					t.Fatalf("cleanup error %v and leftovers %q; want permission error naming the staging path", err, pending)
				}
			} else if len(pending) != 0 {
				t.Fatalf("staging paths left: %q", pending)
			}
			if _, err := os.Lstat(filepath.Join(dir, "second")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("second destination: %v; want absent", err)
			}
			first := filepath.Join(dir, "first")
			if data, err := os.ReadFile(first); err != nil || string(data) != "copy data" {
				t.Fatalf("first destination: %q, %v", data, err)
			}
			batch, ok, err := LastUndoable(log.Path)
			if err != nil || !ok || len(batch.Steps) != 1 || batch.Steps[0].To != first {
				t.Fatalf("undo batch: %+v, %v, %v; want the first copy", batch, ok, err)
			}
		})
	}
}

type failingFinish struct {
	steps []Step
	err   error
}

func (*failingFinish) Begin(Intent) error            { return nil }
func (*failingFinish) Prepared([]PreparedFile) error { return nil }
func (l *failingFinish) Finish(steps []Step) error {
	l.steps = steps
	return l.err
}

func TestExecuteRetriesFirstJournalDirectorySync(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open the unreadable journal directory")
	}
	dir := t.TempDir()
	state := t.TempDir()
	// Allow journal creation by name but deny opening the directory for sync.
	if err := os.Chmod(state, 0o300); err != nil { //nolint:gosec // allow lookup and creation in the test directory
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(state, 0o700); err != nil { //nolint:gosec // restore owner access for cleanup
			t.Error(err)
		}
	})
	path := filepath.Join(state, "nested", "fndr", "journal")
	plan := Plan{{Kind: OpCreate, To: "new.txt"}}
	for _, id := range []string{"first", "retry"} {
		log := BatchLog{Path: path, ID: id}
		result, err := Execute(t.Context(), dir, plan, nil, nil, log)
		if !errors.Is(err, os.ErrPermission) || len(result.Steps) != 0 || result.JournalErr != nil {
			t.Fatalf("%s: Execute got %+v, %v; want permission error before applying", id, result, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("%s: operation directory has %v, %v; want empty", id, entries, err)
		}
		records, err := journal.Read(path)
		if err != nil || len(records) != 0 {
			t.Fatalf("%s: journal has %d records, %v; want empty", id, len(records), err)
		}
	}
	if err := os.Chmod(state, 0o700); err != nil { //nolint:gosec // restore owner access for the successful retry
		t.Fatal(err)
	}
	log := BatchLog{Path: path, ID: "success"}
	result, err := Execute(t.Context(), dir, plan, nil, nil, log)
	if err != nil || result.JournalErr != nil || len(result.Steps) != 1 {
		t.Fatalf("after restoring access: Execute got %+v, %v; want one applied step", result, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteKeepsRenameWhenFinishFails(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "before"), filepath.Join(dir, "after")
	if err := os.WriteFile(from, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := &failingFinish{err: errors.New("final record failed")}
	result, err := Execute(t.Context(), dir, Plan{{Kind: OpRename, From: "before", To: "after"}}, nil, nil, log)
	if err != nil || !errors.Is(result.JournalErr, log.err) {
		t.Fatalf("apply: %v, journal: %v", err, result.JournalErr)
	}
	if len(result.Steps) != 1 || len(log.steps) != 1 || result.Steps[0] != log.steps[0] {
		t.Fatalf("applied %v, journal received %v", result.Steps, log.steps)
	}
	step := result.Steps[0]
	if step.Kind != OpRename || step.From != from || step.To != to {
		t.Fatalf("unexpected step: %+v", step)
	}
	if _, err := os.Lstat(from); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old path: %v", err)
	}
	data, err := os.ReadFile(to)
	if err != nil || string(data) != "original" {
		t.Fatalf("destination: %q, %v", data, err)
	}
}
