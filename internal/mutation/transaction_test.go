package mutation

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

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
